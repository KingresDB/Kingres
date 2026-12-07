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
 * Since 0.4.0 the module reads what the shared credential store (design
 * credential-store-040.md, section 18) writes as well: a key file that is a
 * key ring ("KSK2" and a line feed, then a JSON ring of one or two keys with
 * ids, left by a rekey), a key file that the administrator provides (the
 * setting kingres_ldap_password.key_file; then store.key is not read), and
 * the binary v2 file of the kind ldap.bind (header "KSC2", the key named by
 * its key id, HKDF info "kingres-secret-v2" 0 "ldap.bind" 0 name, authenticated
 * data the length-prefixed list of section 17.2 of the design).  The file of
 * 0.3.x and a raw 32-byte store.key are read as before.  A login that meets a
 * rekey half way reads the files again (up to three times).
 *
 * What the module guarantees.  The password is never put in an error
 * message, a log line, a GUC or a shared structure.  It is held in one
 * static buffer of this process, which is wiped when the authentication of
 * the connection ends (ClientAuthentication_hook) and when the login backend
 * exits (callbacks registered by the hook on its first use in the backend:
 * the ones that the postmaster registers are reset in every child); every
 * other copy is on the stack and wiped before the function returns.
 * The reference is bound to the rule, not only to the name: the tuple of the
 * file must equal the one that the matched rule (MyProcPort->hba) describes
 * (servers, scheme, port, startTls, bind DN, base DN), so a reference copied
 * onto a rule that points to another directory is refused.  A failure ends the login with a plain "LDAP authentication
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
#include <limits.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <unistd.h>

#include <openssl/crypto.h>
#include <openssl/evp.h>
#include <openssl/hmac.h>

#include "common/base64.h"
#include "fmgr.h"
#include "libpq/auth.h"
#include "libpq/hba.h"
#include "lib/stringinfo.h"
#include "libpq/libpq-be.h"
#include "miscadmin.h"
#include "storage/ipc.h"
#include "utils/builtins.h"
#include "utils/guc.h"
#include "utils/memutils.h"

#include "pg_compat.h"

KLP_MODULE_MAGIC();

#define KLP_FAMILY			"kingres-ldap-ref:"
#define KLP_PREFIX			"kingres-ldap-ref:1:"
#define KLP_MAX_NAME		64
#define KLP_DIGITS			32
#define KLP_MAX_FILE		8192
#define KLP_MAX_PASSWORD	1024
#define KLP_MAX_PT			2048	/* the plaintext document of a v2 file */
#define KLP_MAX_INFO		128		/* the HKDF info of either format */
#define KLP_INFO_V1			"kingres-secret-v1"
#define KLP_INFO_V2			"kingres-secret-v2"
#define KLP_KIND			"ldap.bind"
#define KLP_V2_MAGIC		"KSC2"
#define KLP_RING_MAGIC		"KSK2\n"

void		_PG_init(void);

/* the setting; the directory of the secret store of this server */
static char *klp_store_dir = NULL;

/* the key file of the external provider; empty: the key is <store_dir>/store.key */
static char *klp_key_file = NULL;

static char *klp_hook(char *input) pg_attribute_unused();

/* the hook that was there before ours */
#ifdef USE_LDAP
static auth_password_hook_typ klp_prev_hook = NULL;
#endif
static ClientAuthentication_hook_type klp_prev_auth_hook = NULL;

/* the one place where the password is held; wiped after the login */
static char klp_buffer[KLP_MAX_PASSWORD + 1];

/* FATAL for a login; the test function lowers it to ERROR */
static int	klp_elevel = FATAL;

#ifdef KLP_TEST_FUNCS
static uid_t klp_test_uid_shift = 0;	/* tests only: see klp_euid */
#endif

/* ------------------------------------------------------------------ */
/* the sealed file                                                     */

typedef struct KlpSealed
{
	int			field;			/* the member that is being read */
	int			depth;			/* nesting of objects: only the top one is allowed */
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
klp_object_start(void *state)
{
	if (++((KlpSealed *) state)->depth > 1)
		((KlpSealed *) state)->bad = true;	/* a nested object is not in the format */
	return JSON_SUCCESS;
}

static JsonParseErrorType
klp_array_start(void *state)
{
	((KlpSealed *) state)->bad = true;	/* no array is in the format */
	return JSON_SUCCESS;
}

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
			if (tokentype != JSON_TOKEN_NUMBER || s->have_v || strcmp(token, "1") != 0)
				s->bad = true;
			else
			{
				s->v = 1;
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

/* the user id that the files must belong to (the tests of the module can shift it) */
static uid_t
klp_euid(void)
{
#ifdef KLP_TEST_FUNCS
	return geteuid() + klp_test_uid_shift;
#else
	return geteuid();
#endif
}

/*
 * Open the store directory and keep the descriptor: a directory (O_DIRECTORY),
 * not a symbolic link (O_NOFOLLOW), owned by the user of the server and with no
 * access for group or others, checked with fstat on the descriptor that the
 * files are then opened below (openat), so that the directory cannot be
 * changed between the check and the use.  Returns -1 and sets *why.
 */
static int
klp_open_dir(const char *dir, const char **why)
{
	struct stat st;
	int			dfd;

	if (dir == NULL || dir[0] != '/')
	{
		*why = "kingres_ldap_password.store_dir is not set to an absolute path";
		return -1;
	}
	dfd = open(dir, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
	if (dfd < 0)
	{
		*why = "the store directory is missing";
		return -1;
	}
	if (fstat(dfd, &st) != 0 || !S_ISDIR(st.st_mode))
	{
		close(dfd);
		*why = "the store directory is missing";
		return -1;
	}
	if (st.st_uid != klp_euid() || (st.st_mode & (S_IRWXG | S_IRWXO)) != 0)
	{
		close(dfd);
		*why = "the store directory is not private to the server user";
		return -1;
	}
	return dfd;
}

/* Read the open descriptor fd (already checked) completely into buf. */
static bool
klp_read_all(int fd, char *buf, size_t size)
{
	size_t		got = 0;

	while (got < size)
	{
		ssize_t		n = read(fd, buf + got, size - got);

		if (n <= 0)
			return false;
		got += (size_t) n;
	}
	return true;
}

/*
 * Read a file below the store directory that must be the user's own, a
 * regular file, not readable by group or others, no larger than maxlen.
 * Returns the number of bytes read or -1 and sets *why to a fixed text.  A
 * symbolic link is refused, and so is a file that is not regular (a FIFO is
 * opened without blocking and refused by fstat).  The buffer is not
 * terminated.
 */
static ssize_t
klp_read_private(int dfd, const char *fname, char *buf, size_t maxlen, const char **why)
{
	struct stat st;
	int			fd;

	fd = openat(dfd, fname, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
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
	if (st.st_uid != klp_euid() || (st.st_mode & (S_IRWXG | S_IRWXO)) != 0)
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
	if (!klp_read_all(fd, buf, (size_t) st.st_size))
	{
		close(fd);
		*why = "a file of the store cannot be read";
		return -1;
	}
	close(fd);
	return (ssize_t) st.st_size;
}

/*
 * Read the key file of the external provider (the setting key_file), by the
 * rules of readExternalKeyFile of the Go store: the path is resolved (a
 * mounted Secret is a link to a versioned file), the target is opened without
 * following a link, and the type, the owner and the mode are checked on the
 * descriptor that is read.  A regular file that only the server user can
 * reach (no access for group or others), or a file of root with a mode up to
 * 0640 whose group is the group of this process (what a systemd credential or
 * a Kubernetes fsGroup file looks like).  The open is tried three times: a
 * mounted Secret swaps its link while it is updated.
 */
static ssize_t
klp_read_external(const char *path, char *buf, size_t maxlen, const char **why)
{
	struct stat st;
	char		real[PATH_MAX];
	int			fd = -1;

	*why = "the key file cannot be read or is not private to the server user";
	if (path[0] != '/')
	{
		*why = "kingres_ldap_password.key_file is not an absolute path";
		return -1;
	}
	for (int t = 0; t < 3; t++)
	{
		if (realpath(path, real) != NULL)
		{
			fd = open(real, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
			if (fd >= 0)
				break;
		}
		pg_usleep(50000);
	}
	if (fd < 0)
		return -1;
	if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode))
	{
		close(fd);
		return -1;
	}
	if (!((st.st_uid == klp_euid() && (st.st_mode & (S_IRWXG | S_IRWXO)) == 0) ||
		  (st.st_uid == 0 && (st.st_mode & 0777 & ~0640) == 0 && st.st_gid == getegid())))
	{
		close(fd);
		return -1;
	}
	if (st.st_size < 1 || (size_t) st.st_size > maxlen)
	{
		close(fd);
		return -1;
	}
	if (!klp_read_all(fd, buf, (size_t) st.st_size))
	{
		close(fd);
		return -1;
	}
	close(fd);
	return (ssize_t) st.st_size;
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
 * what Go's hkdf.Key(sha256.New, root, nil, info, 32) gives.  info is at most
 * KLP_MAX_INFO bytes.
 */
static bool
klp_derive(const unsigned char *root, const char *info, size_t infolen, unsigned char *okm)
{
	unsigned char zero[32];
	unsigned char prk[32];
	unsigned char msg[KLP_MAX_INFO + 1];
	bool		ok;

	if (infolen > KLP_MAX_INFO)
		return false;
	memset(zero, 0, sizeof(zero));
	memcpy(msg, info, infolen);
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

/* AES-256-GCM open: ct is the ciphertext followed by the 16-byte tag.  Returns the length of the plaintext or -1. */
static int
klp_gcm_open(const unsigned char *okm, const unsigned char *nonce, const unsigned char *aad, size_t aadlen,
			 const unsigned char *ct, int clen, unsigned char *pt)
{
	EVP_CIPHER_CTX *ctx = EVP_CIPHER_CTX_new();
	int			outl = 0,
				finl = 0;
	int			res = -1;

	if (ctx != NULL &&
		EVP_DecryptInit_ex(ctx, EVP_aes_256_gcm(), NULL, NULL, NULL) == 1 &&
		EVP_CIPHER_CTX_ctrl(ctx, EVP_CTRL_GCM_SET_IVLEN, 12, NULL) == 1 &&
		EVP_DecryptInit_ex(ctx, NULL, NULL, okm, nonce) == 1 &&
		EVP_CIPHER_CTX_ctrl(ctx, EVP_CTRL_GCM_SET_TAG, 16, (void *) (ct + clen - 16)) == 1 &&
		EVP_DecryptUpdate(ctx, NULL, &outl, aad, (int) aadlen) == 1 &&
		EVP_DecryptUpdate(ctx, pt, &outl, ct, clen - 16) == 1 &&
		EVP_DecryptFinal_ex(ctx, pt + outl, &finl) == 1)
		res = outl + finl;
	if (ctx)
		EVP_CIPHER_CTX_free(ctx);
	return res;
}

/* ------------------------------------------------------------------ */
/* the key file: a raw key, or a key ring                              */

typedef struct KlpKey
{
	uint32		id;
	unsigned char key[32];
} KlpKey;

typedef struct KlpRing
{
	int			n;				/* 1 or 2 */
	uint32		current;		/* the id of the key that new files are sealed under */
	KlpKey		k[2];
} KlpRing;

/*
 * A tiny reader for the two JSON documents that hold key material (the key
 * ring and the plaintext of a v2 file).  The server's JSON parser is not used
 * for them on purpose: it hands out palloc'ed copies of every string, which
 * would leave a key or a password in freed memory of the login backend.  This
 * reader works in place on a buffer that the caller wipes.  It takes what Go's
 * encoding/json writes and a little more (white space, any order of members),
 * and refuses everything else: no escapes, no unknown member, no repeated
 * member, no nesting that the format does not have.
 */
typedef struct KlpCur
{
	const char *p;
	const char *end;
} KlpCur;

static void
klp_ws(KlpCur *c)
{
	while (c->p < c->end && (*c->p == ' ' || *c->p == '\t' || *c->p == '\n' || *c->p == '\r'))
		c->p++;
}

static bool
klp_ch(KlpCur *c, char ch)
{
	klp_ws(c);
	if (c->p < c->end && *c->p == ch)
	{
		c->p++;
		return true;
	}
	return false;
}

/* a string without escapes: *s and *len are the characters between the quotes (in place) */
static bool
klp_str(KlpCur *c, const char **s, size_t *len)
{
	const char *q;

	klp_ws(c);
	if (c->p >= c->end || *c->p != '"')
		return false;
	q = ++c->p;
	while (c->p < c->end && *c->p != '"')
	{
		if (*c->p == '\\' || (unsigned char) *c->p < 0x20)
			return false;
		c->p++;
	}
	if (c->p >= c->end)
		return false;
	*s = q;
	*len = (size_t) (c->p - q);
	c->p++;
	return true;
}

/* a canonical decimal number of at most 18 digits */
static bool
klp_uint(KlpCur *c, uint64 *v)
{
	const char *q;

	klp_ws(c);
	q = c->p;
	*v = 0;
	while (c->p < c->end && *c->p >= '0' && *c->p <= '9')
	{
		if (c->p - q >= 18)
			return false;
		*v = *v * 10 + (uint64) (*c->p - '0');
		c->p++;
	}
	if (c->p == q || (q[0] == '0' && c->p - q > 1))
		return false;
	return true;
}

static bool
klp_is(const char *s, size_t len, const char *lit)
{
	return strlen(lit) == len && memcmp(s, lit, len) == 0;
}

/* a base64 string of exactly nbytes bytes into out */
static bool
klp_b64_exact(const char *s, size_t len, unsigned char *out, int nbytes)
{
	unsigned char tmp[64];
	int			n;
	bool		ok;

	if (nbytes > 48 || len > 4 * ((size_t) nbytes + 2) / 3 + 4)
		return false;
	n = pg_b64_decode(s, (int) len, tmp, (int) sizeof(tmp));
	ok = (n == nbytes);
	if (ok)
		memcpy(out, tmp, (size_t) nbytes);
	OPENSSL_cleanse(tmp, sizeof(tmp));
	return ok;
}

/* one {"id":N,"key":"..."} of the ring */
static bool
klp_ring_entry(KlpCur *c, KlpKey *e)
{
	bool		have_id = false,
				have_key = false;

	if (!klp_ch(c, '{'))
		return false;
	for (;;)
	{
		const char *name;
		size_t		nlen;

		if (!klp_str(c, &name, &nlen) || !klp_ch(c, ':'))
			return false;
		if (klp_is(name, nlen, "id") && !have_id)
		{
			uint64		v;

			if (!klp_uint(c, &v) || v == 0 || v > 0xFFFFFFFFu)
				return false;
			e->id = (uint32) v;
			have_id = true;
		}
		else if (klp_is(name, nlen, "key") && !have_key)
		{
			const char *s;
			size_t		len;

			if (!klp_str(c, &s, &len) || !klp_b64_exact(s, len, e->key, 32))
				return false;
			have_key = true;
		}
		else
			return false;
		if (klp_ch(c, ','))
			continue;
		return klp_ch(c, '}') && have_id && have_key;
	}
}

/* the ring document that follows the magic: {"current":N,"keys":[{...},{...}]} */
static bool
klp_ring_parse(const char *doc, size_t len, KlpRing *r)
{
	KlpCur		c = {doc, doc + len};
	bool		have_current = false,
				have_keys = false;
	uint64		cur = 0;
	bool		found = false;

	memset(r, 0, sizeof(*r));
	if (!klp_ch(&c, '{'))
		return false;
	for (;;)
	{
		const char *name;
		size_t		nlen;

		if (!klp_str(&c, &name, &nlen) || !klp_ch(&c, ':'))
			return false;
		if (klp_is(name, nlen, "current") && !have_current)
		{
			if (!klp_uint(&c, &cur) || cur == 0 || cur > 0xFFFFFFFFu)
				return false;
			have_current = true;
		}
		else if (klp_is(name, nlen, "keys") && !have_keys)
		{
			if (!klp_ch(&c, '['))
				return false;
			for (;;)
			{
				if (r->n >= 2 || !klp_ring_entry(&c, &r->k[r->n]))
					return false;
				r->n++;
				if (klp_ch(&c, ','))
					continue;
				if (!klp_ch(&c, ']'))
					return false;
				break;
			}
			have_keys = true;
		}
		else
			return false;
		if (klp_ch(&c, ','))
			continue;
		if (!klp_ch(&c, '}'))
			return false;
		break;
	}
	klp_ws(&c);
	if (c.p != c.end || !have_current || !have_keys || r->n < 1)
		return false;
	r->current = (uint32) cur;
	for (int i = 0; i < r->n; i++)
	{
		if (r->k[i].id == r->current)
			found = true;
		for (int j = i + 1; j < r->n; j++)
			if (r->k[j].id == r->k[i].id)
				return false;
	}
	if (!found)
		return false;
	/* the current key first: the order in which a file without a key id is tried */
	if (r->n == 2 && r->k[0].id != r->current)
	{
		KlpKey		t = r->k[0];

		r->k[0] = r->k[1];
		r->k[1] = t;
		OPENSSL_cleanse(&t, sizeof(t));
	}
	return true;
}

/* at least eight distinct byte values (an external key that cannot be random is refused) */
static bool
klp_plausible(const unsigned char *k)
{
	bool		seen[256];
	int			n = 0;

	memset(seen, 0, sizeof(seen));
	for (int i = 0; i < 32; i++)
		if (!seen[k[i]])
		{
			seen[k[i]] = true;
			n++;
		}
	return n >= 8;
}

/* a key file's bytes into a ring: 32 raw bytes (key id 1), or the magic and the ring document */
static const char *
klp_ring_from_bytes(const char *buf, size_t len, bool external, KlpRing *r)
{
	memset(r, 0, sizeof(*r));
	if (len == 32)
	{
		r->n = 1;
		r->current = 1;
		r->k[0].id = 1;
		memcpy(r->k[0].key, buf, 32);
	}
	else if (len > strlen(KLP_RING_MAGIC) && memcmp(buf, KLP_RING_MAGIC, strlen(KLP_RING_MAGIC)) == 0)
	{
		if (!klp_ring_parse(buf + strlen(KLP_RING_MAGIC), len - strlen(KLP_RING_MAGIC), r))
			return "the key ring is damaged";
	}
	else
		return "the key of the store has the wrong size";
	if (external)
		for (int i = 0; i < r->n; i++)
			if (!klp_plausible(r->k[i].key))
				return "the key ring is damaged";
	return NULL;
}

/*
 * Load the keys of this server: from the key file of the setting key_file
 * when it is set, otherwise from store.key of the store directory.  The
 * default file is read again for a moment when it is empty (a first writer is
 * at work); everything else is final.
 */
static const char *
klp_load_ring(int dfd, KlpRing *r, bool *retry)
{
	char		buf[KLP_MAX_FILE];
	const char *why = NULL;
	const char *res;
	ssize_t		flen;

	*retry = false;
	memset(buf, 0, sizeof(buf));
	if (klp_key_file != NULL && klp_key_file[0] != '\0')
	{
		flen = klp_read_external(klp_key_file, buf, sizeof(buf), &why);
		if (flen < 0)
			res = why;
		else
		{
			res = klp_ring_from_bytes(buf, (size_t) flen, true, r);
			/* a file that the administrator replaces without a rename may be seen half written: the caller reads it again */
			*retry = (res != NULL);
		}
	}
	else
	{
		for (int tries = 0;; tries++)
		{
			flen = klp_read_private(dfd, "store.key", buf, sizeof(buf), &why);
			if (flen >= 0)
				break;
			/* only a file of no size (a writer that has not written yet) is waited for */
			if (tries >= 5 || strcmp(why, "a file of the store has an impossible size") != 0)
			{
				OPENSSL_cleanse(buf, sizeof(buf));
				return why;
			}
			pg_usleep(20000);
		}
		res = klp_ring_from_bytes(buf, (size_t) flen, false, r);
	}
	OPENSSL_cleanse(buf, sizeof(buf));
	return res;
}

/* ------------------------------------------------------------------ */
/* the matched rule                                                    */

/*
 * What the rule that matched the connection says about where the password
 * goes: the members of the canonical tuple of the secret (Tuple.Canonical of
 * kingres/control-plane/internal/secretstore).
 */
typedef struct KlpRule
{
	const char *servers;		/* ldapserver: names separated by blanks */
	int			port;			/* ldapport, 0 for the default of the scheme */
	const char *scheme;			/* ldapscheme, NULL for ldap */
	bool		tls;			/* ldaptls */
	const char *basedn;
	const char *binddn;
} KlpRule;

#ifdef KLP_TEST_FUNCS
static bool klp_test_rule_set = false;
static bool klp_in_test = false;
static KlpRule klp_test_rule;
#endif

/* The rule of the connection, or false when the process has none (and the hook then refuses). */
static bool
klp_get_rule(KlpRule *r)
{
#ifdef KLP_TEST_FUNCS
	/* in a test session the rule is the one that the test gave (the pointer of the connection is dangling there: the memory of the startup is gone) */
	if (klp_in_test)
	{
		if (!klp_test_rule_set)
			return false;
		*r = klp_test_rule;
		return true;
	}
#endif
	if (MyProcPort == NULL || MyProcPort->hba == NULL || MyProcPort->hba->ldapserver == NULL)
		return false;
	r->servers = MyProcPort->hba->ldapserver;
	r->port = MyProcPort->hba->ldapport;
	r->scheme = MyProcPort->hba->ldapscheme;
	r->tls = MyProcPort->hba->ldaptls;
	r->basedn = MyProcPort->hba->ldapbasedn;
	r->binddn = MyProcPort->hba->ldapbinddn;
	return true;
}

static void
klp_put(StringInfo b, const char *s)
{
	appendStringInfo(b, "%zu:%s", strlen(s), s);
}

/*
 * The canonical tuple of a secret as the matched rule sees it, in the format
 * of Tuple.Canonical: length-prefixed id, servers (lower case, joined by
 * commas), scheme, port (the default of the scheme when none), startTls,
 * bind DN, base DN.  Returns a palloc'ed string.
 */
static char *
klp_rule_tuple(const char *name, const KlpRule *r)
{
	StringInfoData b;
	char	   *servers = pstrdup(r->servers);
	const char *scheme = (r->scheme && r->scheme[0]) ? r->scheme : "ldap";
	int			port = r->port;
	char		pbuf[16];
	char	   *p;
	char	   *res;

	for (p = servers; *p; p++)
	{
		if (*p == ' ')
			*p = ',';
		else if (*p >= 'A' && *p <= 'Z')
			*p = (char) (*p - 'A' + 'a');
	}
	if (port == 0)
		port = (strcmp(scheme, "ldaps") == 0) ? 636 : 389;
	snprintf(pbuf, sizeof(pbuf), "%d", port);
	initStringInfo(&b);
	klp_put(&b, name);
	klp_put(&b, servers);
	klp_put(&b, scheme);
	klp_put(&b, pbuf);
	klp_put(&b, r->tls ? "true" : "false");
	klp_put(&b, r->binddn ? r->binddn : "");
	klp_put(&b, r->basedn ? r->basedn : "");
	res = b.data;
	pfree(servers);
	return res;
}

/* ------------------------------------------------------------------ */
/* the sealed file, in either of its two formats                       */

/* what the header of a sealed file says, whichever format it is in */
typedef struct KlpFile
{
	int			ver;			/* 1: the JSON file of 0.3.x, 2: the binary file of the shared store */
	uint32		keyid;			/* version 2 only */
	char		gen[24];		/* the generation as decimal text (it is part of the authenticated data) */
	char	   *tuple;			/* palloc'ed, NUL terminated */
	unsigned char nonce[12];
	unsigned char ct[KLP_MAX_FILE]; /* the ciphertext and the tag */
	int			ctlen;
} KlpFile;

#define KLP_BAD_FORMAT "the stored secret file is not in the expected format"

static uint32
klp_be32(const unsigned char *p)
{
	return ((uint32) p[0] << 24) | ((uint32) p[1] << 16) | ((uint32) p[2] << 8) | (uint32) p[3];
}

/* the file of 0.3.x: a JSON object of six members, read with the server's parser (nothing in it is secret) */
static const char *
klp_parse_v1(char *file, size_t flen, KlpFile *f)
{
	KlpSealed	s;
	JsonLexContext lex;
	JsonSemAction sem;
	JsonParseErrorType jr;
	int			nlen;
	char	   *end = NULL;
	long long	g;

	memset(&s, 0, sizeof(s));
	sem.semstate = &s;
	sem.object_start = klp_object_start;
	sem.object_end = NULL;
	sem.array_start = klp_array_start;
	sem.array_end = NULL;
	sem.object_field_start = klp_field_start;
	sem.object_field_end = NULL;
	sem.array_element_start = NULL;
	sem.array_element_end = NULL;
	sem.scalar = klp_scalar;
	KLP_MAKE_LEXER(&lex, file, flen);
	jr = pg_parse_json(&lex, &sem);
	freeJsonLexContext(&lex);
	if (jr != JSON_SUCCESS || s.bad || !s.have_v || !s.have_kind || !s.have_gen || !s.have_tuple ||
		!s.have_nonce || !s.have_ct || s.v != 1 || strcmp(s.kind, "active") != 0 || !klp_canonical_gen(s.gen))
		return KLP_BAD_FORMAT;
	errno = 0;
	g = strtoll(s.gen, &end, 10);
	if (errno != 0 || end == s.gen || *end != '\0' || g < 1)
		return KLP_BAD_FORMAT;
	nlen = pg_b64_decode(s.nonce, (int) strlen(s.nonce), f->nonce, (int) sizeof(f->nonce));
	f->ctlen = pg_b64_decode(s.ct, (int) strlen(s.ct), f->ct, (int) sizeof(f->ct));
	if (nlen != 12 || f->ctlen < 17 || f->ctlen > KLP_MAX_PASSWORD + 16)
		return KLP_BAD_FORMAT;
	f->ver = 1;
	strlcpy(f->gen, s.gen, sizeof(f->gen));
	f->tuple = s.tuple;
	return NULL;
}

/* the file of the shared store (design 17.2), for the kind ldap.bind */
static const char *
klp_parse_v2(const unsigned char *b, size_t len, KlpFile *f)
{
	uint64		gen;
	size_t		kl,
				bl,
				restlen;
	const unsigned char *rest;

	if (len < 22 || b[4] != 2)
		return KLP_BAD_FORMAT;
	f->keyid = klp_be32(b + 5);
	gen = ((uint64) klp_be32(b + 9) << 32) | klp_be32(b + 13);
	kl = b[17];
	if (len < 18 + kl + 4 || gen < 1 || gen > (uint64) PG_INT64_MAX)
		return KLP_BAD_FORMAT;
	if (kl != strlen(KLP_KIND) || memcmp(b + 18, KLP_KIND, kl) != 0)
		return "the stored secret is not an LDAP bind password";
	bl = klp_be32(b + 18 + kl);
	rest = b + 22 + kl;
	restlen = len - 22 - kl;
	if (restlen < 12 || bl > restlen - 12)
		return KLP_BAD_FORMAT;
	f->ctlen = (int) (restlen - 12 - bl);
	if (f->ctlen < 17 || f->ctlen > KLP_MAX_PT + 16 || f->keyid == 0)
		return KLP_BAD_FORMAT;
	memcpy(f->nonce, rest + bl, 12);
	memcpy(f->ct, rest + bl + 12, (size_t) f->ctlen);
	snprintf(f->gen, sizeof(f->gen), "%llu", (unsigned long long) gen);
	f->tuple = palloc(bl + 1);
	memcpy(f->tuple, rest, bl);
	f->tuple[bl] = '\0';
	if (strlen(f->tuple) != bl)
		return KLP_BAD_FORMAT;
	f->ver = 2;
	return NULL;
}

/* the authenticated data of the file of 0.3.x: "kingres-secret-v1" 0 name 0 "active" 0 gen 0 tuple */
static unsigned char *
klp_aad_v1(const char *name, const KlpFile *f, size_t *len)
{
	size_t		n = strlen(KLP_INFO_V1) + 1 + strlen(name) + 1 + strlen("active") + 1 + strlen(f->gen) + 1 + strlen(f->tuple);
	unsigned char *a = palloc(n + 1);
	size_t		o = 0;

	memcpy(a + o, KLP_INFO_V1, strlen(KLP_INFO_V1));
	o += strlen(KLP_INFO_V1);
	a[o++] = 0;
	memcpy(a + o, name, strlen(name));
	o += strlen(name);
	a[o++] = 0;
	memcpy(a + o, "active", 6);
	o += 6;
	a[o++] = 0;
	memcpy(a + o, f->gen, strlen(f->gen));
	o += strlen(f->gen);
	a[o++] = 0;
	memcpy(a + o, f->tuple, strlen(f->tuple));
	o += strlen(f->tuple);
	Assert(o == n);
	*len = o;
	return a;
}

static size_t
klp_aad_put(unsigned char *a, size_t o, const char *s, size_t len)
{
	a[o] = (unsigned char) (len >> 24);
	a[o + 1] = (unsigned char) (len >> 16);
	a[o + 2] = (unsigned char) (len >> 8);
	a[o + 3] = (unsigned char) len;
	memcpy(a + o + 4, s, len);
	return o + 4 + len;
}

/* the authenticated data of the shared store: the length-prefixed list (info, id, kind, slot, generation, key id, binding), design 17.2 */
static unsigned char *
klp_aad_v2(const char *name, const KlpFile *f, size_t *len)
{
	char		kid[16];
	size_t		n;
	unsigned char *a;
	size_t		o = 0;

	snprintf(kid, sizeof(kid), "%u", (unsigned int) f->keyid);
	n = 7 * 4 + strlen(KLP_INFO_V2) + strlen(name) + strlen(KLP_KIND) + strlen("active") + strlen(f->gen) + strlen(kid) + strlen(f->tuple);
	a = palloc(n + 1);
	o = klp_aad_put(a, o, KLP_INFO_V2, strlen(KLP_INFO_V2));
	o = klp_aad_put(a, o, name, strlen(name));
	o = klp_aad_put(a, o, KLP_KIND, strlen(KLP_KIND));
	o = klp_aad_put(a, o, "active", 6);
	o = klp_aad_put(a, o, f->gen, strlen(f->gen));
	o = klp_aad_put(a, o, kid, strlen(kid));
	o = klp_aad_put(a, o, f->tuple, strlen(f->tuple));
	Assert(o == n);
	*len = o;
	return a;
}

/*
 * The plaintext of a v2 file is {"f":{"password":"<base64>"},"t":"<token>"}
 * (any order, white space allowed, no other member).  The password is
 * decoded straight into out.  Returns its length, or -1.
 */
static int
klp_v2_password(const unsigned char *pt, int ptlen, char *out)
{
	KlpCur		c = {(const char *) pt, (const char *) pt + ptlen};
	bool		have_f = false,
				have_t = false,
				have_pw = false;
	int			outlen = -1;

	if (!klp_ch(&c, '{'))
		return -1;
	for (;;)
	{
		const char *name;
		size_t		nlen;

		if (!klp_str(&c, &name, &nlen) || !klp_ch(&c, ':'))
			return -1;
		if (klp_is(name, nlen, "f") && !have_f)
		{
			if (!klp_ch(&c, '{'))
				return -1;
			for (;;)
			{
				const char *fname,
						   *val;
				size_t		fl,
							vl;

				if (!klp_str(&c, &fname, &fl) || !klp_ch(&c, ':') || !klp_is(fname, fl, "password") || have_pw ||
					!klp_str(&c, &val, &vl))
					return -1;
				outlen = pg_b64_decode(val, (int) vl, (uint8 *) out, KLP_MAX_PASSWORD + 1);
				if (outlen < 1)
					return -1;
				have_pw = true;
				if (klp_ch(&c, ','))
					continue;
				if (!klp_ch(&c, '}'))
					return -1;
				break;
			}
			have_f = true;
		}
		else if (klp_is(name, nlen, "t") && !have_t)
		{
			const char *val;
			size_t		vl;

			if (!klp_str(&c, &val, &vl))
				return -1;
			have_t = true;
		}
		else
			return -1;
		if (klp_ch(&c, ','))
			continue;
		if (!klp_ch(&c, '}'))
			return -1;
		break;
	}
	klp_ws(&c);
	if (c.p != c.end || !have_f || !have_pw)
		return -1;
	return outlen;
}

/*
 * Open the secret with the keys of the ring.  *retry says that the failure may
 * be a rekey that was half way between the reading of the file and the reading
 * of the keys (a key id that the ring does not hold, or a file that no key
 * opens), so that the caller reads both again.
 */
static const char *
klp_open_with_ring(const KlpRing *ring, const char *name, const KlpFile *f, char *out, bool *retry)
{
	static const char *const nokey = "the stored secret does not open with the key of this server";
	unsigned char okm[32];
	unsigned char pt[KLP_MAX_PT + 16];
	unsigned char *aad;
	size_t		aadlen;
	int			ptlen = -1;
	const char *result = NULL;

	*retry = false;
	memset(okm, 0, sizeof(okm));
	memset(pt, 0, sizeof(pt));
	if (f->ver == 1)
	{
		/* a file of 0.3.x carries no key id: each key of the ring is tried, the current one first */
		aad = klp_aad_v1(name, f, &aadlen);
		for (int i = 0; i < ring->n && ptlen < 0; i++)
			if (klp_derive(ring->k[i].key, KLP_INFO_V1, strlen(KLP_INFO_V1), okm))
				ptlen = klp_gcm_open(okm, f->nonce, aad, aadlen, f->ct, f->ctlen, pt);
		pfree(aad);
		if (ptlen < 0)
		{
			*retry = true;
			result = nokey;
		}
		else if (ptlen < 1 || ptlen > KLP_MAX_PASSWORD || memchr(pt, '\0', (size_t) ptlen) != NULL)
			result = "the stored secret has an impossible length";
		else
		{
			memcpy(out, pt, (size_t) ptlen);
			out[ptlen] = '\0';
		}
	}
	else
	{
		const KlpKey *key = NULL;
		char		info[KLP_MAX_INFO + 1];
		int			infolen;

		for (int i = 0; i < ring->n; i++)
			if (ring->k[i].id == f->keyid)
				key = &ring->k[i];
		infolen = snprintf(info, sizeof(info), "%s%c%s%c%s", KLP_INFO_V2, 0, KLP_KIND, 0, name);
		if (key == NULL)
		{
			*retry = true;
			result = nokey;
		}
		else
		{
			aad = klp_aad_v2(name, f, &aadlen);
			if (infolen > 0 && klp_derive(key->key, info, (size_t) infolen, okm))
				ptlen = klp_gcm_open(okm, f->nonce, aad, aadlen, f->ct, f->ctlen, pt);
			pfree(aad);
			if (ptlen < 0)
			{
				*retry = true;
				result = nokey;
			}
			else
			{
				int			n = klp_v2_password(pt, ptlen, out);

				if (n < 1 || n > KLP_MAX_PASSWORD || memchr(out, '\0', (size_t) n) != NULL)
				{
					OPENSSL_cleanse(out, KLP_MAX_PASSWORD + 1);
					result = "the stored secret has an impossible length";
				}
				else
					out[n] = '\0';
			}
		}
	}
	OPENSSL_cleanse(pt, sizeof(pt));
	OPENSSL_cleanse(okm, sizeof(okm));
	return result;
}

/*
 * Open the active slot of the secret and put the password in out (NUL
 * terminated, at most KLP_MAX_PASSWORD bytes).  Returns NULL on success, or
 * a fixed text that says why not.  Nothing that comes from a file is part
 * of the text.  The tuple of the file must be the one that the matched rule
 * describes: a reference copied onto a rule that points elsewhere is refused.
 *
 * Both formats are read, the key comes from the key ring of store.key or of
 * the external key file, and a login that meets a rekey half way reads the
 * file and the keys again (up to three times, 20 ms apart).
 */
static const char *
klp_resolve(const char *dir, const char *name, size_t namelen, const char *digits, char *out)
{
	char		fname[KLP_MAX_NAME + 32];
	char		name0[KLP_MAX_NAME + 1];
	char		file[KLP_MAX_FILE + 1];
	char		want[KLP_DIGITS + 1];
	KlpFile    *f = NULL;
	KlpRing		ring;
	ssize_t		flen;
	const char *why = NULL;
	KlpRule		rule;
	char	   *ruletuple = NULL;
	int			dfd;
	const char *result = "the stored secret could not be opened";

	/* every secret is wiped on every way out of this function */
	memset(&ring, 0, sizeof(ring));
	memcpy(name0, name, namelen);
	name0[namelen] = '\0';

	dfd = klp_open_dir(dir, &why);
	if (dfd < 0)
	{
		result = why;
		goto done;
	}
	snprintf(fname, sizeof(fname), "%s.active.sealed", name0);
	f = palloc0(sizeof(KlpFile));

	for (int attempt = 0;; attempt++)
	{
		bool		retry = false;
		bool		ldretry = false;

		if (f->tuple)
			pfree(f->tuple);
		memset(f, 0, sizeof(*f));
		if (ruletuple)
		{
			pfree(ruletuple);
			ruletuple = NULL;
		}

		flen = klp_read_private(dfd, fname, file, KLP_MAX_FILE, &why);
		if (flen < 0)
		{
			result = why;
			goto done;
		}
		file[flen] = '\0';
		why = (flen >= 4 && memcmp(file, KLP_V2_MAGIC, 4) == 0) ?
			klp_parse_v2((const unsigned char *) file, (size_t) flen, f) :
			klp_parse_v1(file, (size_t) flen, f);
		if (why != NULL)
		{
			result = why;
			goto done;
		}

		/* the secret must be the one that this reference was made for ... */
		if (!klp_digits(f->tuple, want) || strcmp(want, digits) != 0)
		{
			result = "the stored secret is for another destination than the rule";
			goto done;
		}
		/* ... and the one that the rule that matched the connection describes (the reference may have been copied onto another rule) */
		if (!klp_get_rule(&rule))
		{
			result = "the rule that matched the connection is not known";
			goto done;
		}
		ruletuple = klp_rule_tuple(name0, &rule);
		if (strcmp(ruletuple, f->tuple) != 0)
		{
			result = "the stored secret is for another destination than the rule";
			goto done;
		}

		ldretry = false;
		why = klp_load_ring(dfd, &ring, &ldretry);
		if (why != NULL)
		{
			if (ldretry && attempt < 2)
			{
				pg_usleep(20000);
				continue;
			}
			result = why;
			goto done;
		}
		result = klp_open_with_ring(&ring, name0, f, out, &retry);
		OPENSSL_cleanse(&ring, sizeof(ring));
		if (result == NULL || !retry || attempt >= 2)
			break;
		pg_usleep(20000);
	}

done:
	if (dfd >= 0)
		close(dfd);
	OPENSSL_cleanse(&ring, sizeof(ring));
	if (f)
	{
		if (f->tuple)
			pfree(f->tuple);
		OPENSSL_cleanse(f, sizeof(*f));
		pfree(f);
	}
	if (ruletuple)
		pfree(ruletuple);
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


/*
 * The wipe at the end of the process.  It is registered here, on the first
 * use in the login backend, and not in _PG_init: the callbacks that the
 * postmaster registers are reset in every child (InitPostmasterChild calls
 * on_exit_reset), so a registration made at load time never runs in a
 * backend.  It is registered twice, as a before_shmem_exit callback (which
 * also runs on the way out of a FATAL) and as a proc_exit callback.
 */
static bool klp_exit_registered = false;

#ifdef KLP_TEST_FUNCS
static char *klp_test_exit_path = NULL;
#endif

static void
klp_wipe_at_exit(int code, Datum arg)
{
#ifdef KLP_TEST_FUNCS
	if (klp_test_exit_path)
	{
		FILE	   *f = fopen(klp_test_exit_path, "a");
		bool		dirty = false;

		for (size_t i = 0; i < sizeof(klp_buffer); i++)
			if (klp_buffer[i] != 0)
				dirty = true;
		if (f)
		{
			fputs(dirty ? "dirty\n" : "clean\n", f);
			fclose(f);
		}
	}
#endif
	klp_wipe();
}

static void
klp_register_wipe(void)
{
	if (klp_exit_registered)
		return;
	klp_exit_registered = true;
	before_shmem_exit(klp_wipe_at_exit, (Datum) 0);
	on_proc_exit(klp_wipe_at_exit, (Datum) 0);
}

/*
 * The hook.  A reference is replaced by the password of its secret; any
 * other text goes to the previous hook (the server's own, which returns it
 * as it is).  A reference that cannot be used ends the login: the server
 * must never bind with an empty or a made-up password, which a directory
 * may take for an anonymous bind.  The code is the one of a wrong password
 * (28P01), so that the error code says nothing more than a failed login.
 */
static char *
klp_hook(char *input)
{
	const char *name;
	size_t		namelen;
	const char *digits;
	bool		shaped;
	const char *why;
	char		shown[KLP_MAX_NAME + 1];
	const char *user = (MyProcPort && MyProcPort->user_name) ? MyProcPort->user_name : "";

	if (!klp_parse_marker(input, &name, &namelen, &digits, &shaped))
	{
#ifdef USE_LDAP
		if (klp_prev_hook)
			return klp_prev_hook(input);
#endif
		return input;
	}

	klp_register_wipe();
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
				(errcode(ERRCODE_INVALID_PASSWORD),
				 errmsg("LDAP authentication failed for user \"%s\"", user),
				 errdetail_log("The stored LDAP bind password \"%s\" could not be used: %s.", shown, why)));
		return NULL;			/* not reached for FATAL; the test function never uses it */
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
	DefineCustomStringVariable("kingres_ldap_password.key_file",
							   "The key file that the administrator provides for the secret store (secrets-key-file of kingresd); empty means store.key in the store directory.",
							   NULL,
							   &klp_key_file,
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
}

/* ------------------------------------------------------------------ */
/* test functions (built only for the tests of the module)             */

#ifdef KLP_TEST_FUNCS

PG_FUNCTION_INFO_V1(klp_test_hook);
PG_FUNCTION_INFO_V1(klp_test_after_auth);
PG_FUNCTION_INFO_V1(klp_test_buffer_clear);
PG_FUNCTION_INFO_V1(klp_test_auth_hook_installed);
PG_FUNCTION_INFO_V1(klp_test_exit_file);
PG_FUNCTION_INFO_V1(klp_test_uid_shift_set);

/*
 * Runs the hook the way the server does, with the rule given in the
 * arguments (servers, port, scheme, startTls, base DN, bind DN) standing for
 * the matched rule (a NULL servers means that the connection has no rule),
 * but a failure is an ERROR of the call instead of the end of the process.
 */
Datum
klp_test_hook(PG_FUNCTION_ARGS)
{
	char	   *in = text_to_cstring(PG_GETARG_TEXT_PP(0));
	char	   *res;
	int			saved = klp_elevel;

	klp_in_test = true;
	klp_test_rule_set = !PG_ARGISNULL(1);
	if (klp_test_rule_set)
	{
		klp_test_rule.servers = text_to_cstring(PG_GETARG_TEXT_PP(1));
		klp_test_rule.port = PG_ARGISNULL(2) ? 0 : PG_GETARG_INT32(2);
		klp_test_rule.scheme = PG_ARGISNULL(3) ? NULL : text_to_cstring(PG_GETARG_TEXT_PP(3));
		klp_test_rule.tls = !PG_ARGISNULL(4) && PG_GETARG_BOOL(4);
		klp_test_rule.basedn = PG_ARGISNULL(5) ? NULL : text_to_cstring(PG_GETARG_TEXT_PP(5));
		klp_test_rule.binddn = PG_ARGISNULL(6) ? NULL : text_to_cstring(PG_GETARG_TEXT_PP(6));
	}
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

/* is the server's hook for the end of the authentication the one of this module? */
Datum
klp_test_auth_hook_installed(PG_FUNCTION_ARGS)
{
	PG_RETURN_BOOL(ClientAuthentication_hook == klp_after_auth);
}

/* the file that the exit callbacks append a line to ("dirty" when the buffer still held the password, then "clean") */
Datum
klp_test_exit_file(PG_FUNCTION_ARGS)
{
	klp_test_exit_path = MemoryContextStrdup(TopMemoryContext, text_to_cstring(PG_GETARG_TEXT_PP(0)));
	PG_RETURN_BOOL(true);
}

/* shifts the user id that the files must belong to, so that "a file of another user" can be tested without root */
Datum
klp_test_uid_shift_set(PG_FUNCTION_ARGS)
{
	klp_test_uid_shift = (uid_t) PG_GETARG_INT32(0);
	PG_RETURN_BOOL(true);
}

#endif							/* KLP_TEST_FUNCS */
