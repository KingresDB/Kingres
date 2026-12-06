/*-------------------------------------------------------------------------
 *
 * kingres_ldap_password.c
 *	  Gives the bind password of an LDAP search-and-bind rule to the server
 *	  at login time, so that pg_hba.conf never holds it.
 *
 * PostgreSQL reads the bind password from the option ldapbindpasswd of a
 * line of pg_hba.conf and writes the matched line to its log when a login
 * fails.  This module sets ldap_password_hook (src/backend/libpq/auth.c),
 * which the server applies to that option before it binds.  kingresd writes
 * not the password but a reference into the option:
 *
 *	   kingres-ldap-ref:1:<name>:<32 hex digits>
 *
 * <name> is the name of the secret (1 to 64 of A-Z a-z 0-9 _ -) and the
 * digits are the first 16 bytes of the SHA-256 of the canonical tuple of the
 * secret (the directory servers, scheme, port, startTls, bind DN and base DN
 * it may be sent to).  The hook opens the sealed file that kingresd keeps in
 * the secret store directory (the setting kingres_ldap_password.store_dir):
 *
 *	   <dir>/store.key              32 bytes, the root key of this server
 *	   <dir>/<name>.active.sealed   JSON: {"v":1,"kind":"active","gen":N,
 *									"tuple":"...","nonce":"b64","ct":"b64"}
 *
 * The password is AES-256-GCM sealed under a key derived from the root key
 * (HKDF-SHA-256, no salt, info "kingres-secret-v1"); the authenticated data
 * is "kingres-secret-v1" 0x00 name 0x00 "active" 0x00 gen 0x00 tuple (the
 * Go code of kingres/control-plane/internal/secretstore is the other side
 * of this format).  The tuple of the file must hash to the digits of the
 * reference: a secret that was made for another destination is refused.
 *
 * What the module guarantees.  The password is never put in an error
 * message, a log line, a GUC or a shared structure.  It is held in one
 * static buffer of this process, which is wiped when the authentication of
 * the connection ends (ClientAuthentication_hook) and when the process
 * exits; every other copy is on the stack and wiped before the function
 * returns.  A failure ends the login with a plain "LDAP authentication
 * failed" for the client and a fixed reason in the server log, and never
 * lets the server bind with an empty password.  The directory and the files
 * must belong to the user of the server process and give nothing to group or
 * others; a symbolic link is refused.  A value that is not a reference is
 * passed to the previous hook unchanged.
 *
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 * SPDX-License-Identifier: AGPL-3.0-only
 *
 * IDENTIFICATION
 *	  contrib/kingres_ldap_password/src/kingres_ldap_password.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include <fcntl.h>
#include <sys/stat.h>
#include <unistd.h>

#include <openssl/crypto.h>
#include <openssl/evp.h>
#include <openssl/hmac.h>

#include "common/base64.h"
#include "fmgr.h"
#include "libpq/auth.h"
#include "libpq/libpq-be.h"
#include "miscadmin.h"
#include "storage/ipc.h"
#include "utils/builtins.h"
#include "utils/guc.h"

#include "pg_compat.h"

KLP_MODULE_MAGIC();

#define KLP_FAMILY			"kingres-ldap-ref:"
#define KLP_PREFIX			"kingres-ldap-ref:1:"
#define KLP_MAX_NAME		64
#define KLP_DIGITS			32
#define KLP_MAX_FILE		8192
#define KLP_MAX_PASSWORD	1024
#define KLP_INFO			"kingres-secret-v1"

void		_PG_init(void);

/* the setting; the directory of the secret store of this server */
static char *klp_store_dir = NULL;

/* the hook that was there before ours */
#ifdef USE_LDAP
static auth_password_hook_typ klp_prev_hook = NULL;
#endif
static ClientAuthentication_hook_type klp_prev_auth_hook = NULL;

/* the one place where the password is held; wiped after the login */
static char klp_buffer[KLP_MAX_PASSWORD + 1];

/* FATAL for a login; the test function lowers it to ERROR */
static int	klp_elevel = FATAL;

/* ------------------------------------------------------------------ */
/* the sealed file                                                     */

typedef struct KlpSealed
{
	int			field;			/* the member that is being read */
	bool		have_v, have_kind, have_gen, have_tuple, have_nonce, have_ct;
	bool		bad;
	int			v;
	char		kind[16];
	char		gen[24];
	char	   *tuple;
	char	   *nonce;
	char	   *ct;
} KlpSealed;

enum
{
	KLP_F_NONE, KLP_F_V, KLP_F_KIND, KLP_F_GEN, KLP_F_TUPLE, KLP_F_NONCE, KLP_F_CT, KLP_F_OTHER
};

static JsonParseErrorType
klp_field_start(void *state, char *fname, bool isnull)
{
	KlpSealed  *s = (KlpSealed *) state;

	if (strcmp(fname, "v") == 0)
		s->field = KLP_F_V;
	else if (strcmp(fname, "kind") == 0)
		s->field = KLP_F_KIND;
	else if (strcmp(fname, "gen") == 0)
		s->field = KLP_F_GEN;
	else if (strcmp(fname, "tuple") == 0)
		s->field = KLP_F_TUPLE;
	else if (strcmp(fname, "nonce") == 0)
		s->field = KLP_F_NONCE;
	else if (strcmp(fname, "ct") == 0)
		s->field = KLP_F_CT;
	else
		s->field = KLP_F_OTHER;
	pfree(fname);
	return JSON_SUCCESS;
}

static JsonParseErrorType
klp_scalar(void *state, char *token, JsonTokenType tokentype)
{
	KlpSealed  *s = (KlpSealed *) state;

	switch (s->field)
	{
		case KLP_F_V:
			if (tokentype != JSON_TOKEN_NUMBER || s->have_v)
				s->bad = true;
			else
			{
				s->v = atoi(token);
				s->have_v = true;
			}
			break;
		case KLP_F_KIND:
			if (tokentype != JSON_TOKEN_STRING || s->have_kind || strlen(token) >= sizeof(s->kind))
				s->bad = true;
			else
			{
				strlcpy(s->kind, token, sizeof(s->kind));
				s->have_kind = true;
			}
			break;
		case KLP_F_GEN:
			if (tokentype != JSON_TOKEN_NUMBER || s->have_gen || strlen(token) >= sizeof(s->gen))
				s->bad = true;
			else
			{
				strlcpy(s->gen, token, sizeof(s->gen));
				s->have_gen = true;
			}
			break;
		case KLP_F_TUPLE:
			if (tokentype != JSON_TOKEN_STRING || s->have_tuple)
				s->bad = true;
			else
			{
				s->tuple = pstrdup(token);
				s->have_tuple = true;
			}
			break;
		case KLP_F_NONCE:
			if (tokentype != JSON_TOKEN_STRING || s->have_nonce)
				s->bad = true;
			else
			{
				s->nonce = pstrdup(token);
				s->have_nonce = true;
			}
			break;
		case KLP_F_CT:
			if (tokentype != JSON_TOKEN_STRING || s->have_ct)
				s->bad = true;
			else
			{
				s->ct = pstrdup(token);
				s->have_ct = true;
			}
			break;
		default:
			break;
	}
	s->field = KLP_F_NONE;
	return JSON_SUCCESS;
}

/* ------------------------------------------------------------------ */
/* reading the files                                                   */

/*
 * Read a file that must be the user's own, a regular file, not readable by
 * group or others, no larger than maxlen.  Returns the number of bytes read
 * or -1 and sets *why to a fixed text.  A symbolic link is refused.  The
 * buffer is not terminated.
 */
static ssize_t
klp_read_private(const char *path, char *buf, size_t maxlen, const char **why)
{
	struct stat st;
	int			fd;
	size_t		got = 0;

	fd = open(path, O_RDONLY | O_NOFOLLOW | O_CLOEXEC);
	if (fd < 0)
	{
		*why = (errno == ENOENT) ? "a file of the store is missing" : "a file of the store cannot be opened";
		return -1;
	}
	if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode))
	{
		close(fd);
		*why = "a file of the store is not a regular file";
		return -1;
	}
	if (st.st_uid != geteuid() || (st.st_mode & (S_IRWXG | S_IRWXO)) != 0)
	{
		close(fd);
		*why = "a file of the store is not private to the server user";
		return -1;
	}
	if (st.st_size < 1 || (size_t) st.st_size > maxlen)
	{
		close(fd);
		*why = "a file of the store has an impossible size";
		return -1;
	}
	while (got < (size_t) st.st_size)
	{
		ssize_t		n = read(fd, buf + got, (size_t) st.st_size - got);

		if (n <= 0)
		{
			close(fd);
			*why = "a file of the store cannot be read";
			return -1;
		}
		got += (size_t) n;
	}
	close(fd);
	return (ssize_t) got;
}

static bool
klp_valid_name(const char *s, size_t len)
{
	if (len < 1 || len > KLP_MAX_NAME)
		return false;
	for (size_t i = 0; i < len; i++)
	{
		char		c = s[i];

		if (!((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'))
			return false;
	}
	return true;
}

/* HMAC-SHA-256 of one message; out is 32 bytes. */
static bool
klp_hmac(const unsigned char *key, size_t keylen, const unsigned char *msg, size_t msglen, unsigned char *out)
{
	unsigned int outlen = 32;

	return HMAC(EVP_sha256(), key, (int) keylen, msg, msglen, out, &outlen) != NULL && outlen == 32;
}

/*
 * HKDF-SHA-256 with no salt (a salt of 32 zero bytes), one block of output:
 * what Go's hkdf.Key(sha256.New, root, nil, "kingres-secret-v1", 32) gives.
 */
static bool
klp_derive(const unsigned char *root, unsigned char *okm)
{
	unsigned char zero[32];
	unsigned char prk[32];
	unsigned char msg[sizeof(KLP_INFO) + 1];
	size_t		infolen = strlen(KLP_INFO);
	bool		ok;

	memset(zero, 0, sizeof(zero));
	memcpy(msg, KLP_INFO, infolen);
	msg[infolen] = 0x01;
	ok = klp_hmac(zero, sizeof(zero), root, 32, prk) &&
		klp_hmac(prk, sizeof(prk), msg, infolen + 1, okm);
	OPENSSL_cleanse(prk, sizeof(prk));
	return ok;
}

/* the first KLP_DIGITS hex digits of the SHA-256 of text */
static bool
klp_digits(const char *text, char *out)
{
	unsigned char md[EVP_MAX_MD_SIZE];
	unsigned int mdlen = 0;
	static const char hex[] = "0123456789abcdef";

	if (EVP_Digest(text, strlen(text), md, &mdlen, EVP_sha256(), NULL) != 1 || mdlen != 32)
		return false;
	for (int i = 0; i < KLP_DIGITS / 2; i++)
	{
		out[2 * i] = hex[md[i] >> 4];
		out[2 * i + 1] = hex[md[i] & 15];
	}
	out[KLP_DIGITS] = '\0';
	return true;
}

/* Is the text a canonical decimal number (what Go's FormatInt writes)? */
static bool
klp_canonical_gen(const char *s)
{
	size_t		n = strlen(s);

	if (n < 1 || n > 18)
		return false;
	if (s[0] == '0')
		return n == 1;
	for (size_t i = 0; i < n; i++)
		if (s[i] < '0' || s[i] > '9')
			return false;
	return true;
}

/*
 * Open the active slot of the secret and put the password in out (NUL
 * terminated, at most KLP_MAX_PASSWORD bytes).  Returns NULL on success, or
 * a fixed text that says why not.  Nothing that comes from a file is part
 * of the text.
 */
static const char *
klp_resolve(const char *dir, const char *name, size_t namelen, const char *digits, char *out)
{
	struct stat st;
	char		path[MAXPGPATH];
	char		name0[KLP_MAX_NAME + 1];
	unsigned char root[32];
	unsigned char okm[32];
	char		file[KLP_MAX_FILE + 1];
	ssize_t		flen;
	const char *why = NULL;
	KlpSealed	s;
	JsonLexContext lex;
	JsonSemAction sem;
	JsonParseErrorType jr;
	char		want[KLP_DIGITS + 1];
	unsigned char nonce[16];
	unsigned char ct[KLP_MAX_FILE];
	int			nlen,
				clen;
	char	   *aad = NULL;
	size_t		aadlen;
	EVP_CIPHER_CTX *ctx = NULL;
	unsigned char pt[KLP_MAX_PASSWORD + 16];
	int			outl = 0,
				finl = 0;
	const char *result = "the stored secret could not be opened";
	int			tries;

	memcpy(name0, name, namelen);
	name0[namelen] = '\0';

	if (dir == NULL || dir[0] != '/')
		return "kingres_ldap_password.store_dir is not set to an absolute path";
	if (stat(dir, &st) != 0 || !S_ISDIR(st.st_mode))
		return "the store directory is missing";
	if (st.st_uid != geteuid() || (st.st_mode & (S_IRWXG | S_IRWXO)) != 0)
		return "the store directory is not private to the server user";

	/* the key: a first writer may not have written it yet, so look again for a moment */
	snprintf(path, sizeof(path), "%s/store.key", dir);
	for (tries = 0;; tries++)
	{
		flen = klp_read_private(path, (char *) root, sizeof(root), &why);
		if (flen == (ssize_t) sizeof(root))
			break;
		if (flen >= 0 || tries >= 5)
		{
			if (flen >= 0)
				why = "the key of the store has the wrong size";
			OPENSSL_cleanse(root, sizeof(root));
			return why;
		}
		/* klp_read_private refused a file of another size as impossible: only that case waits */
		if (strcmp(why, "a file of the store has an impossible size") != 0)
			return why;
		pg_usleep(20000);
	}

	snprintf(path, sizeof(path), "%s/%s.active.sealed", dir, name0);
	flen = klp_read_private(path, file, KLP_MAX_FILE, &why);
	if (flen < 0)
	{
		OPENSSL_cleanse(root, sizeof(root));
		return why;
	}
	file[flen] = '\0';

	memset(&s, 0, sizeof(s));
	memset(&sem, 0, sizeof(sem));
	sem.semstate = &s;
	sem.object_field_start = klp_field_start;
	sem.scalar = klp_scalar;
	KLP_MAKE_LEXER(&lex, file, (size_t) flen);
	jr = pg_parse_json(&lex, &sem);
	freeJsonLexContext(&lex);
	if (jr != JSON_SUCCESS || s.bad || !s.have_v || !s.have_kind || !s.have_gen || !s.have_tuple ||
		!s.have_nonce || !s.have_ct || s.v != 1 || strcmp(s.kind, "active") != 0 || !klp_canonical_gen(s.gen))
	{
		result = "the stored secret file is not in the expected format";
		goto done;
	}

	/* the secret must be the one that this reference was made for */
	if (!klp_digits(s.tuple, want) || strcmp(want, digits) != 0)
	{
		result = "the stored secret is for another destination than the rule";
		goto done;
	}

	nlen = pg_b64_decode(s.nonce, (int) strlen(s.nonce), nonce, (int) sizeof(nonce));
	clen = pg_b64_decode(s.ct, (int) strlen(s.ct), ct, (int) sizeof(ct));
	if (nlen != 12 || clen < 17 || clen > KLP_MAX_PASSWORD + 16)
	{
		result = "the stored secret file is not in the expected format";
		goto done;
	}

	if (!klp_derive(root, okm))
	{
		result = "the key could not be derived";
		goto done;
	}

	aadlen = strlen(KLP_INFO) + 1 + namelen + 1 + strlen("active") + 1 + strlen(s.gen) + 1 + strlen(s.tuple);
	aad = palloc(aadlen + 1);
	{
		size_t		o = 0;

		memcpy(aad + o, KLP_INFO, strlen(KLP_INFO));
		o += strlen(KLP_INFO);
		aad[o++] = 0;
		memcpy(aad + o, name0, namelen);
		o += namelen;
		aad[o++] = 0;
		memcpy(aad + o, "active", 6);
		o += 6;
		aad[o++] = 0;
		memcpy(aad + o, s.gen, strlen(s.gen));
		o += strlen(s.gen);
		aad[o++] = 0;
		memcpy(aad + o, s.tuple, strlen(s.tuple));
		o += strlen(s.tuple);
		Assert(o == aadlen);
	}

	ctx = EVP_CIPHER_CTX_new();
	if (ctx == NULL ||
		EVP_DecryptInit_ex(ctx, EVP_aes_256_gcm(), NULL, NULL, NULL) != 1 ||
		EVP_CIPHER_CTX_ctrl(ctx, EVP_CTRL_GCM_SET_IVLEN, 12, NULL) != 1 ||
		EVP_DecryptInit_ex(ctx, NULL, NULL, okm, nonce) != 1 ||
		EVP_CIPHER_CTX_ctrl(ctx, EVP_CTRL_GCM_SET_TAG, 16, ct + clen - 16) != 1 ||
		EVP_DecryptUpdate(ctx, NULL, &outl, (unsigned char *) aad, (int) aadlen) != 1 ||
		EVP_DecryptUpdate(ctx, pt, &outl, ct, clen - 16) != 1 ||
		EVP_DecryptFinal_ex(ctx, pt + outl, &finl) != 1)
	{
		/* a wrong key, a changed file and a changed tuple all end here */
		result = "the stored secret does not open with the key of this server";
		goto done;
	}
	outl += finl;
	if (outl < 1 || outl > KLP_MAX_PASSWORD || memchr(pt, '\0', (size_t) outl) != NULL)
	{
		result = "the stored secret has an impossible length";
		goto done;
	}
	memcpy(out, pt, (size_t) outl);
	out[outl] = '\0';
	result = NULL;

done:
	if (ctx)
		EVP_CIPHER_CTX_free(ctx);
	OPENSSL_cleanse(pt, sizeof(pt));
	OPENSSL_cleanse(okm, sizeof(okm));
	OPENSSL_cleanse(root, sizeof(root));
	OPENSSL_cleanse(ct, sizeof(ct));
	if (aad)
		pfree(aad);
	return result;
}

/* ------------------------------------------------------------------ */
/* the hook                                                            */

/*
 * Split a reference into the name and the digits.  Anything that begins with
 * "kingres-ldap-ref:" is ours, and a reference of another version or one that
 * is damaged is refused by the caller (never handed to the directory as a
 * password): *ok says whether the text has the shape of version 1.  Returns
 * false when the text is not a reference of this module at all.
 */
static bool
klp_parse_marker(const char *in, const char **name, size_t *namelen, const char **digits, bool *ok)
{
	const char *p;
	const char *colon;

	*ok = false;
	*name = "";
	*namelen = 0;
	*digits = "";
	if (strncmp(in, KLP_FAMILY, strlen(KLP_FAMILY)) != 0)
		return false;
	if (strncmp(in, KLP_PREFIX, strlen(KLP_PREFIX)) != 0)
		return true;
	p = in + strlen(KLP_PREFIX);
	colon = strchr(p, ':');
	if (colon == NULL)
		return true;
	*name = p;
	*namelen = (size_t) (colon - p);
	*digits = colon + 1;
	*ok = true;
	return true;
}

static bool
klp_valid_digits(const char *d)
{
	if (strlen(d) != KLP_DIGITS)
		return false;
	for (int i = 0; i < KLP_DIGITS; i++)
		if (!((d[i] >= '0' && d[i] <= '9') || (d[i] >= 'a' && d[i] <= 'f')))
			return false;
	return true;
}

static void
klp_wipe(void)
{
	explicit_bzero(klp_buffer, sizeof(klp_buffer));
}

static void
klp_wipe_at_exit(int code, Datum arg)
{
	klp_wipe();
}

/*
 * The hook.  A reference is replaced by the password of its secret; any
 * other text goes to the previous hook (the server's own, which returns it
 * as it is).  A reference that cannot be used ends the login: the server
 * must never bind with an empty or a made-up password, which a directory
 * may take for an anonymous bind.
 */
static char *
klp_hook(char *input)
{
	const char *name;
	size_t		namelen;
	const char *digits;
	bool		shaped;

	if (!klp_parse_marker(input, &name, &namelen, &digits, &shaped))
	{
#ifdef USE_LDAP
		if (klp_prev_hook)
			return klp_prev_hook(input);
#endif
		return input;
	}
	{
		const char *why;
		char		shown[KLP_MAX_NAME + 1];
		const char *user = (MyProcPort && MyProcPort->user_name) ? MyProcPort->user_name : "";

		if (!shaped || !klp_valid_name(name, namelen) || !klp_valid_digits(digits))
			why = "the reference in pg_hba.conf is malformed";
		else
			why = klp_resolve(klp_store_dir, name, namelen, digits, klp_buffer);
		if (why != NULL)
		{
			klp_wipe();
			/* the name is shown only after it was checked to be a safe name */
			if (klp_valid_name(name, namelen))
			{
				memcpy(shown, name, namelen);
				shown[namelen] = '\0';
			}
			else
				strlcpy(shown, "(invalid)", sizeof(shown));
			ereport(klp_elevel,
					(errcode(ERRCODE_INVALID_AUTHORIZATION_SPECIFICATION),
					 errmsg("LDAP authentication failed for user \"%s\"", user),
					 errdetail_log("The stored LDAP bind password \"%s\" could not be used: %s.", shown, why)));
			return NULL;		/* not reached for FATAL; the test function never uses it */
		}
	}
	return klp_buffer;
}

/* the password is wiped as soon as the authentication of the connection has an answer */
static void
klp_after_auth(Port *port, int status)
{
	klp_wipe();
	if (klp_prev_auth_hook)
		klp_prev_auth_hook(port, status);
}

void
_PG_init(void)
{
	if (!process_shared_preload_libraries_in_progress)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("kingres_ldap_password must be loaded through shared_preload_libraries")));

	DefineCustomStringVariable("kingres_ldap_password.store_dir",
							   "The directory of the secret store of this server, which holds the stored LDAP bind passwords.",
							   NULL,
							   &klp_store_dir,
							   "",
							   PGC_POSTMASTER,
							   0,
							   NULL, NULL, NULL);
	MarkGUCPrefixReserved("kingres_ldap_password");

#ifdef USE_LDAP
	klp_prev_hook = ldap_password_hook;
	ldap_password_hook = klp_hook;
#else
	ereport(LOG,
			(errmsg("kingres_ldap_password: this server is built without LDAP, so the module has nothing to do")));
#endif
	klp_prev_auth_hook = ClientAuthentication_hook;
	ClientAuthentication_hook = klp_after_auth;
	on_proc_exit(klp_wipe_at_exit, (Datum) 0);
}

/* ------------------------------------------------------------------ */
/* test functions (built only for the tests of the module)             */

#ifdef KLP_TEST_FUNCS

PG_FUNCTION_INFO_V1(klp_test_hook);
PG_FUNCTION_INFO_V1(klp_test_after_auth);
PG_FUNCTION_INFO_V1(klp_test_buffer_clear);

/* runs the hook the way the server does, but a failure is an ERROR of this call and not the end of the process */
Datum
klp_test_hook(PG_FUNCTION_ARGS)
{
	char	   *in = text_to_cstring(PG_GETARG_TEXT_PP(0));
	char	   *res;
	int			saved = klp_elevel;

	klp_elevel = ERROR;
	PG_TRY();
	{
		res = klp_hook(in);
	}
	PG_FINALLY();
	{
		klp_elevel = saved;
	}
	PG_END_TRY();
	PG_RETURN_TEXT_P(cstring_to_text(res));
}

Datum
klp_test_after_auth(PG_FUNCTION_ARGS)
{
	klp_after_auth(NULL, 0);
	PG_RETURN_BOOL(true);
}

Datum
klp_test_buffer_clear(PG_FUNCTION_ARGS)
{
	for (size_t i = 0; i < sizeof(klp_buffer); i++)
		if (klp_buffer[i] != 0)
			PG_RETURN_BOOL(false);
	PG_RETURN_BOOL(true);
}

#endif							/* KLP_TEST_FUNCS */
