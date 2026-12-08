// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package notaryproof

import (
	"errors"
	"fmt"
	"math/big"
)

// keySize is the length of a public key.
const keySize = 32

// The three reasons a key is refused. Check wraps keyOne of them.
var (
	errKeyNotCanonical = errors.New("it is not the canonical encoding of a point (a coordinate is not below 2^255 - 19, or the sign bit is set on a zero coordinate), and the same point has another encoding")
	errKeyNotOnCurve   = errors.New("it is not the encoding of a point of the curve")
	errKeySmallOrder   = errors.New("the point has small order (one of the eight points of order 1, 2, 4 and 8), and a signature under such a key proves nothing")
)

var (
	keyOne    = big.NewInt(1)
	keyTwo    = big.NewInt(2)
	keyPrime  = new(big.Int).Sub(new(big.Int).Lsh(keyOne, 255), big.NewInt(19))
	keyPMinus = new(big.Int).Sub(keyPrime, keyTwo)                      // exponent of the inverse
	keyEuler  = new(big.Int).Rsh(new(big.Int).Sub(keyPrime, keyOne), 1) // (p-1)/2
	keyCurveD = func() *big.Int {
		num := new(big.Int).Neg(big.NewInt(121665))
		den := new(big.Int).ModInverse(big.NewInt(121666), keyPrime)
		return num.Mul(num, den).Mod(num, keyPrime)
	}()
)

func keyMod(x *big.Int) *big.Int { return x.Mod(x, keyPrime) }

func keyInv(a *big.Int) *big.Int { return new(big.Int).Exp(a, keyPMinus, keyPrime) }

// xSquared is (y^2 - 1) / (d y^2 + 1); false when the denominator is zero.
func keyXSquared(y *big.Int) (*big.Int, bool) {
	y2 := keyMod(new(big.Int).Mul(y, y))
	u := keyMod(new(big.Int).Sub(y2, keyOne))
	v := keyMod(new(big.Int).Add(keyMod(new(big.Int).Mul(keyCurveD, y2)), keyOne))
	if v.Sign() == 0 {
		return nil, false
	}
	return keyMod(u.Mul(u, keyInv(v))), true
}

// Check returns nil when key may be used as a public key, and otherwise an
// error that wraps errKeyNotCanonical, errKeyNotOnCurve or errKeySmallOrder and says
// which test failed. A key of the wrong length is refused too.
// checkEd25519 refuses a public key that is not the canonical encoding of a point of the curve of small order or off the curve (the same three tests as the extension and the verifier apply to every key; see the edkey package of the verifier).
func checkEd25519(key []byte) error {
	if len(key) != keySize {
		return fmt.Errorf("a public key has %d bytes, expected %d", len(key), keySize)
	}
	sign := key[31]&0x80 != 0
	// little endian to big endian, without the sign bit
	be := make([]byte, keySize)
	for i := range be {
		be[keySize-1-i] = key[i]
	}
	be[0] &= 0x7f
	y := new(big.Int).SetBytes(be)
	if y.Cmp(keyPrime) >= 0 {
		return errKeyNotCanonical
	}
	x2, ok := keyXSquared(y)
	if !ok {
		return errKeyNotOnCurve
	}
	if e := new(big.Int).Exp(x2, keyEuler, keyPrime); e.Sign() != 0 && e.Cmp(keyOne) != 0 {
		return errKeyNotOnCurve
	}
	if sign && x2.Sign() == 0 {
		return errKeyNotCanonical
	}
	for round := 0; round < 3; round++ {
		x2, ok = keyXSquared(y)
		if !ok {
			return errKeyNotOnCurve
		}
		y2 := keyMod(new(big.Int).Mul(y, y))
		num := keyMod(new(big.Int).Add(y2, x2))
		den := keyMod(new(big.Int).Add(keyMod(new(big.Int).Sub(keyTwo, y2)), x2))
		if den.Sign() == 0 {
			return errKeyNotOnCurve
		}
		y = keyMod(num.Mul(num, keyInv(den)))
	}
	if y.Cmp(keyOne) == 0 {
		return errKeySmallOrder
	}
	return nil
}
