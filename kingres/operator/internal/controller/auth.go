// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
)

// MadeByAnnotation marks a Secret that the operator made itself, so that it
// removes only those at the end of the formation (design 13.3).
const MadeByAnnotation = "db.kingresdb.com/made-by-operator"

// DefaultAdminUser is the first administrator when the user gave a Secret
// without a name.
const DefaultAdminUser = "root_admin"

func randomText(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	// URL-safe base64 without padding: no character that a shell or a URL changes.
	s := base64.RawURLEncoding.EncodeToString(b)
	return s[:n], nil
}

// ensureAuthSecrets makes the Secrets of design 13.3 that are absent: the first
// administrator (read only during the formation), the operator's account and the
// formation key. A Secret that exists is never changed. The pods mount the
// formation key, so it must exist before the StatefulSet does.
func (r *Reconciler) ensureAuthSecrets(ctx context.Context, kc *v1.KingresCluster) error {
	prefix := builder.SecretPrefix(kc)
	type want struct {
		name string
		data func() (map[string][]byte, error)
	}
	pw := func(key string, n int) func() (map[string][]byte, error) {
		return func() (map[string][]byte, error) {
			v, err := randomText(n)
			return map[string][]byte{key: []byte(v)}, err
		}
	}
	for _, w := range []want{
		{prefix + "-formation", pw("key", 48)},
		{prefix + "-operator", pw("password", 32)},
		{prefix + "-admin-bootstrap", func() (map[string][]byte, error) {
			v, err := randomText(24)
			return map[string][]byte{"admin-username": []byte(DefaultAdminUser), "admin-password": []byte(v)}, err
		}},
	} {
		var cur corev1.Secret
		err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: w.name}, &cur)
		if err == nil {
			continue // the user's, or made earlier: never overwritten
		}
		if !apierrors.IsNotFound(err) {
			return err
		}
		// A formed cluster whose admin Secret was deleted must not get a new one: it
		// would not match the cluster. Only the formation reads it.
		if strings.HasSuffix(w.name, "-admin-bootstrap") && kc.FormationComplete() {
			continue
		}
		// The operator's own account and the formation key of a formed cluster are not made
		// again (review M3): a new password would not be the one of the account in the cluster,
		// and the operator would be locked out; a new key would not match a server that is
		// added later. The person restores them.
		if kc.FormationComplete() {
			return &ErrSecretMissing{Name: w.name, Hint: secretHint(w.name)}
		}
		data, err := w.data()
		if err != nil {
			return err
		}
		s := &corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: w.name, Namespace: kc.Namespace, Labels: builder.Labels(kc.Name),
				Annotations: map[string]string{MadeByAnnotation: "true"}},
			Type: corev1.SecretTypeOpaque, Data: data,
		}
		if err := r.Create(ctx, s); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("making the Secret %s: %w", w.name, err)
		}
	}
	return nil
}

// ErrSecretMissing is returned when a Secret that the operator must not make again
// (the cluster is formed) is gone.
type ErrSecretMissing struct{ Name, Hint string }

func (e *ErrSecretMissing) Error() string {
	return fmt.Sprintf("the Secret %s is missing and the cluster is formed, so the operator does not make it again: %s", e.Name, e.Hint)
}

func secretHint(name string) string {
	if strings.HasSuffix(name, "-operator") {
		return "put back the password of the account k8s_operator (key password), or reset that account in the console with the password of a new Secret of this name"
	}
	return "put back the formation key (key key): a server that is added later derives its setup token from it"
}

// formedMessage is the message of the Formed condition. The Secret of the first
// administrator is kept after the formation (the operator never deletes it): when the
// operator made it, the message says where the password is and that the person should
// change it and delete the Secret. A Secret that the user made is the user's.
func (r *Reconciler) formedMessage(ctx context.Context, kc *v1.KingresCluster) string {
	const base = "the cluster is formed"
	name := builder.SecretPrefix(kc) + "-admin-bootstrap"
	var s corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &s); err != nil || s.Annotations[MadeByAnnotation] != "true" {
		return base
	}
	return base + "; the first administrator's password is in the Secret " + name + " (made by the operator and kept): sign in, change the password, then delete the Secret"
}
