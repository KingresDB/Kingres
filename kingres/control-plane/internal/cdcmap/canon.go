// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Canon returns the canonical text of a value of a family (design section 4, "Values"). It is the one form in which the source side and the target side meet in the
// cutover's verification: the same function reads what the source's connector sent (already turned into the family's text) and what the target prints under the fixed
// formats of rule C7 (UTC, ISO dates, bytea_output = hex, full-precision floats, IntervalStyle = iso_8601). It never rounds and never converts a zone; an input
// that is not of the family is an error naming the family, never the value.
//
// floatBits is 32 or 64 and matters only for the family float: the shortest text that reads back to the same value is that of a 4-byte or an 8-byte float.
func Canon(f Family, s string, floatBits int) (string, error) {
	switch f {
	case FamInt:
		return canonInt(s)
	case FamDecimal:
		return canonDecimal(s)
	case FamFloat:
		return canonFloat(s, floatBits)
	case FamBool:
		return canonBool(s)
	case FamDate:
		return canonDate(s)
	case FamTime:
		return canonTime(s)
	case FamTimestamp:
		return canonTimestamp(s, false)
	case FamTimestampTZ:
		return canonTimestamp(s, true)
	case FamInterval:
		return canonInterval(s)
	case FamText:
		if !utf8.ValidString(s) {
			return "", errors.New("text: not valid UTF-8")
		}
		if strings.IndexByte(s, 0) >= 0 {
			return "", errors.New("text: contains a NUL")
		}
		return s, nil
	case FamBytes:
		return canonBytes(s)
	case FamJSON:
		return canonJSON(s)
	case FamUUID:
		return canonUUID(s)
	case FamOther:
		if !utf8.ValidString(s) {
			return "", errors.New("other: not valid UTF-8")
		}
		return s, nil
	}
	return "", fmt.Errorf("unknown family %q", string(f))
}

func errFam(f Family) error { return fmt.Errorf("not a value of the family %s", string(f)) }

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func canonInt(s string) (string, error) {
	neg := false
	t := s
	if strings.HasPrefix(t, "-") {
		neg, t = true, t[1:]
	} else if strings.HasPrefix(t, "+") {
		t = t[1:]
	}
	if !allDigits(t) {
		return "", errFam(FamInt)
	}
	t = strings.TrimLeft(t, "0")
	if t == "" {
		return "0", nil
	}
	if neg {
		return "-" + t, nil
	}
	return t, nil
}

// maxExponent bounds the exponent of a decimal that is written out in full.
const maxExponent = 200000

func canonDecimal(s string) (string, error) {
	switch strings.ToLower(s) {
	case "nan":
		return "NaN", nil
	case "infinity", "+infinity", "inf", "+inf":
		return "Infinity", nil
	case "-infinity", "-inf":
		return "-Infinity", nil
	}
	t := s
	neg := false
	if strings.HasPrefix(t, "-") {
		neg, t = true, t[1:]
	} else if strings.HasPrefix(t, "+") {
		t = t[1:]
	}
	exp := 0
	if i := strings.IndexAny(t, "eE"); i >= 0 {
		e, err := strconv.Atoi(t[i+1:])
		if err != nil || e > maxExponent || e < -maxExponent {
			return "", errFam(FamDecimal)
		}
		exp, t = e, t[:i]
	}
	ip, fp := t, ""
	if i := strings.IndexByte(t, '.'); i >= 0 {
		ip, fp = t[:i], t[i+1:]
	}
	if ip == "" && fp == "" {
		return "", errFam(FamDecimal)
	}
	if (ip != "" && !allDigits(ip)) || (fp != "" && !allDigits(fp)) {
		return "", errFam(FamDecimal)
	}
	digits := ip + fp
	point := len(ip) + exp
	switch {
	case point <= 0:
		digits = strings.Repeat("0", -point) + digits
		point = 0
	case point > len(digits):
		digits += strings.Repeat("0", point-len(digits))
	}
	ipart, fpart := digits[:point], strings.TrimRight(digits[point:], "0")
	ipart = strings.TrimLeft(ipart, "0")
	if ipart == "" {
		ipart = "0"
	}
	out := ipart
	if fpart != "" {
		out += "." + fpart
	}
	if neg && out != "0" {
		out = "-" + out
	}
	return out, nil
}

func canonFloat(s string, bits int) (string, error) {
	switch strings.ToLower(s) {
	case "nan":
		return "NaN", nil
	case "infinity", "+infinity", "inf", "+inf":
		return "Infinity", nil
	case "-infinity", "-inf":
		return "-Infinity", nil
	}
	if bits != 32 {
		bits = 64
	}
	v, err := strconv.ParseFloat(s, bits)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return "", errFam(FamFloat)
	}
	return strconv.FormatFloat(v, 'g', -1, bits), nil
}

func canonBool(s string) (string, error) {
	switch strings.ToLower(s) {
	case "t", "true", "1", "y", "yes", "on":
		return "t", nil
	case "f", "false", "0", "n", "no", "off":
		return "f", nil
	}
	return "", errFam(FamBool)
}

// date --------------------------------------------------------------------------------------------------------------------------------------------------------

type ymd struct {
	year  int // astronomical: 1 BC is 0
	month int
	day   int
}

func daysIn(y, m int) int {
	switch m {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	}
	leap := (y%4 == 0 && y%100 != 0) || y%400 == 0
	if leap {
		return 29
	}
	return 28
}

// splitBC removes a trailing BC marker.
func splitBC(s string) (string, bool) {
	t := strings.TrimSpace(s)
	if strings.HasSuffix(t, " BC") {
		return strings.TrimSpace(strings.TrimSuffix(t, " BC")), true
	}
	if strings.HasSuffix(t, "BC") && len(t) > 2 && t[len(t)-3] >= '0' && t[len(t)-3] <= '9' {
		return strings.TrimSuffix(t, "BC"), true
	}
	return t, false
}

func parseDatePart(s string, bc bool) (ymd, error) {
	parts := strings.Split(s, "-")
	if len(parts) != 3 {
		return ymd{}, errFam(FamDate)
	}
	for _, p := range parts {
		if !allDigits(p) || len(p) > 9 {
			return ymd{}, errFam(FamDate)
		}
	}
	y, _ := strconv.Atoi(parts[0])
	m, _ := strconv.Atoi(parts[1])
	d, _ := strconv.Atoi(parts[2])
	if y < 1 {
		return ymd{}, errFam(FamDate)
	}
	if bc {
		y = 1 - y
	}
	if m < 1 || m > 12 || d < 1 || d > daysIn(y, m) {
		return ymd{}, errFam(FamDate)
	}
	return ymd{y, m, d}, nil
}

func (d ymd) String() string {
	y, suffix := d.year, ""
	if y <= 0 {
		y, suffix = 1-y, " BC"
	}
	return fmt.Sprintf("%04d-%02d-%02d%s", y, d.month, d.day, suffix)
}

func canonDate(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "infinity", "+infinity":
		return "infinity", nil
	case "-infinity":
		return "-infinity", nil
	}
	body, bc := splitBC(s)
	d, err := parseDatePart(body, bc)
	if err != nil {
		return "", err
	}
	return d.String(), nil
}

// time of day ----------------------------------------------------------------------------------------------------------------------------------------------

type tod struct {
	h, m, s int
	ns      int // 0..999999999
}

func parseTod(s string) (tod, error) {
	main, frac := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		main, frac = s[:i], s[i+1:]
	}
	parts := strings.Split(main, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return tod{}, errFam(FamTime)
	}
	var v [3]int
	for i, p := range parts {
		if !allDigits(p) || len(p) > 2 {
			return tod{}, errFam(FamTime)
		}
		v[i], _ = strconv.Atoi(p)
	}
	if v[0] > 24 || v[1] > 59 || v[2] > 60 {
		return tod{}, errFam(FamTime)
	}
	if v[0] == 24 && (v[1] != 0 || v[2] != 0 || strings.Trim(frac, "0") != "") {
		return tod{}, errFam(FamTime)
	}
	ns := 0
	if frac != "" {
		if !allDigits(frac) || len(frac) > 9 {
			return tod{}, errFam(FamTime)
		}
		ns, _ = strconv.Atoi(frac + strings.Repeat("0", 9-len(frac)))
	}
	return tod{v[0], v[1], v[2], ns}, nil
}

func (t tod) String() string {
	out := fmt.Sprintf("%02d:%02d:%02d", t.h, t.m, t.s)
	if t.ns != 0 {
		out += "." + strings.TrimRight(fmt.Sprintf("%09d", t.ns), "0")
	}
	return out
}

func canonTime(s string) (string, error) {
	t, err := parseTod(strings.TrimSpace(s))
	if err != nil {
		return "", err
	}
	return t.String(), nil
}

// timestamps --------------------------------------------------------------------------------------------------------------------------------------------

// splitOffset splits a trailing zone offset (+HH, +HH:MM, +HH:MM:SS, -..., Z) from the clock text and returns it in seconds.
func splitOffset(s string) (clock string, off int, ok bool) {
	if strings.HasSuffix(s, "Z") {
		return strings.TrimSuffix(s, "Z"), 0, true
	}
	i := strings.LastIndexAny(s, "+-")
	if i < 0 || i < strings.IndexByte(s, ':') {
		return s, 0, false
	}
	sign := 1
	if s[i] == '-' {
		sign = -1
	}
	parts := strings.Split(s[i+1:], ":")
	if len(parts) > 3 {
		return s, 0, false
	}
	var v [3]int
	for k, p := range parts {
		if !allDigits(p) || len(p) > 2 {
			return s, 0, false
		}
		v[k], _ = strconv.Atoi(p)
	}
	if v[0] > 15 || v[1] > 59 || v[2] > 59 {
		return s, 0, false
	}
	return strings.TrimSpace(s[:i]), sign * (v[0]*3600 + v[1]*60 + v[2]), true
}

func canonTimestamp(s string, withZone bool) (string, error) {
	fam := FamTimestamp
	if withZone {
		fam = FamTimestampTZ
	}
	t := strings.TrimSpace(s)
	switch strings.ToLower(t) {
	case "infinity", "+infinity":
		return "infinity", nil
	case "-infinity":
		return "-infinity", nil
	}
	body, bc := splitBC(t)
	// the BC marker follows the zone in PostgreSQL's output ("... +00 BC"), so it is split before and after
	off, haveOff := 0, false
	if withZone {
		clock, o, ok := splitOffset(body)
		if !ok {
			return "", errFam(fam)
		}
		body, off, haveOff = clock, o, true
	}
	_ = haveOff
	sep := strings.IndexAny(body, " T")
	if sep < 0 {
		return "", errFam(fam)
	}
	d, err := parseDatePart(strings.TrimSpace(body[:sep]), bc)
	if err != nil {
		return "", errFam(fam)
	}
	tm, err := parseTod(strings.TrimSpace(body[sep+1:]))
	if err != nil {
		return "", errFam(fam)
	}
	if !withZone {
		if tm.h == 24 {
			// 24:00:00 is the next day's midnight
			u := time.Date(d.year, time.Month(d.month), d.day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
			d, tm = ymd{u.Year(), int(u.Month()), u.Day()}, tod{}
		}
		out := d.String()
		suffix := ""
		if strings.HasSuffix(out, " BC") {
			out, suffix = strings.TrimSuffix(out, " BC"), " BC"
		}
		return out + " " + tm.String() + suffix, nil
	}
	u := time.Date(d.year, time.Month(d.month), d.day, tm.h, tm.m, tm.s, tm.ns, time.UTC).Add(-time.Duration(off) * time.Second)
	d = ymd{u.Year(), int(u.Month()), u.Day()}
	tm = tod{u.Hour(), u.Minute(), u.Second(), u.Nanosecond()}
	out := d.String()
	suffix := ""
	if strings.HasSuffix(out, " BC") {
		out, suffix = strings.TrimSuffix(out, " BC"), " BC"
	}
	return out + " " + tm.String() + "+00" + suffix, nil
}

// interval ----------------------------------------------------------------------------------------------------------------------------------------------------

var nsPerSec = big.NewInt(1_000_000_000)

// parseSigned reads a signed decimal with an optional fraction as a whole number of units and a fraction in nanoseconds-of-unit (nine digits).
func parseUnit(s string) (neg bool, whole *big.Int, frac int64, ok bool) {
	t := s
	if strings.HasPrefix(t, "-") {
		neg, t = true, t[1:]
	} else if strings.HasPrefix(t, "+") {
		t = t[1:]
	}
	ip, fp := t, ""
	if i := strings.IndexAny(t, ".,"); i >= 0 {
		ip, fp = t[:i], t[i+1:]
	}
	if ip == "" {
		ip = "0"
	}
	if !allDigits(ip) || (fp != "" && !allDigits(fp)) || len(fp) > 9 {
		return false, nil, 0, false
	}
	w, ok2 := new(big.Int).SetString(ip, 10)
	if !ok2 {
		return false, nil, 0, false
	}
	if fp != "" {
		fv, _ := strconv.ParseInt(fp+strings.Repeat("0", 9-len(fp)), 10, 64)
		frac = fv
	}
	return neg, w, frac, true
}

func canonInterval(s string) (string, error) {
	t := strings.TrimSpace(s)
	sign := 1
	if strings.HasPrefix(t, "-") {
		sign, t = -1, t[1:]
	}
	if !strings.HasPrefix(t, "P") {
		return "", errFam(FamInterval)
	}
	t = t[1:]
	months := new(big.Int)
	days := new(big.Int)
	ns := new(big.Int) // total nanoseconds of the time part
	inTime := false
	num := ""
	if t == "" {
		return "", errFam(FamInterval)
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c == 'T':
			if inTime || num != "" {
				return "", errFam(FamInterval)
			}
			inTime = true
		case (c >= '0' && c <= '9') || c == '-' || c == '+' || c == '.' || c == ',':
			num += string(c)
		default:
			if num == "" {
				return "", errFam(FamInterval)
			}
			neg, w, frac, ok := parseUnit(num)
			num = ""
			if !ok {
				return "", errFam(FamInterval)
			}
			v := new(big.Int).Set(w)
			fracNS := big.NewInt(frac)
			if neg {
				v.Neg(v)
				fracNS.Neg(fracNS)
			}
			if !inTime {
				if frac != 0 {
					return "", errFam(FamInterval) // a fraction of a year, month, week or day is not carried
				}
				switch c {
				case 'Y':
					months.Add(months, new(big.Int).Mul(v, big.NewInt(12)))
				case 'M':
					months.Add(months, v)
				case 'W':
					days.Add(days, new(big.Int).Mul(v, big.NewInt(7)))
				case 'D':
					days.Add(days, v)
				default:
					return "", errFam(FamInterval)
				}
				continue
			}
			var unit int64
			switch c {
			case 'H':
				unit = 3600
			case 'M':
				unit = 60
			case 'S':
				unit = 1
			default:
				return "", errFam(FamInterval)
			}
			if unit != 1 && frac != 0 {
				return "", errFam(FamInterval)
			}
			x := new(big.Int).Mul(v, new(big.Int).Mul(big.NewInt(unit), nsPerSec))
			x.Add(x, fracNS)
			ns.Add(ns, x)
		}
	}
	if num != "" {
		return "", errFam(FamInterval)
	}
	if sign < 0 {
		months.Neg(months)
		days.Neg(days)
		ns.Neg(ns)
	}
	return formatInterval(months, days, ns), nil
}

func formatInterval(months, days, ns *big.Int) string {
	if months.Sign() == 0 && days.Sign() == 0 && ns.Sign() == 0 {
		return "PT0S"
	}
	var b strings.Builder
	b.WriteString("P")
	if months.Sign() != 0 {
		y, m := new(big.Int).QuoRem(months, big.NewInt(12), new(big.Int))
		if y.Sign() != 0 {
			b.WriteString(y.String() + "Y")
		}
		if m.Sign() != 0 {
			b.WriteString(m.String() + "M")
		}
	}
	if days.Sign() != 0 {
		b.WriteString(days.String() + "D")
	}
	if ns.Sign() != 0 {
		b.WriteString("T")
		neg := ns.Sign() < 0
		a := new(big.Int).Abs(ns)
		secs, rem := new(big.Int).QuoRem(a, nsPerSec, new(big.Int))
		h, r := new(big.Int).QuoRem(secs, big.NewInt(3600), new(big.Int))
		mi, se := new(big.Int).QuoRem(r, big.NewInt(60), new(big.Int))
		sg := ""
		if neg {
			sg = "-"
		}
		if h.Sign() != 0 {
			b.WriteString(sg + h.String() + "H")
		}
		if mi.Sign() != 0 {
			b.WriteString(sg + mi.String() + "M")
		}
		if se.Sign() != 0 || rem.Sign() != 0 {
			b.WriteString(sg + se.String())
			if rem.Sign() != 0 {
				b.WriteString("." + strings.TrimRight(fmt.Sprintf("%09d", rem.Int64()), "0"))
			}
			b.WriteString("S")
		}
	}
	return b.String()
}

// bytes, json, uuid --------------------------------------------------------------------------------------------------------------------------------------

func canonBytes(s string) (string, error) {
	t := s
	switch {
	case strings.HasPrefix(t, "\\x"), strings.HasPrefix(t, "\\X"), strings.HasPrefix(t, "0x"), strings.HasPrefix(t, "0X"):
		t = t[2:]
	}
	t = strings.ToLower(t)
	if len(t)%2 != 0 {
		return "", errFam(FamBytes)
	}
	if _, err := hex.DecodeString(t); err != nil {
		return "", errFam(FamBytes)
	}
	return t, nil
}

func canonUUID(s string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	t = strings.TrimPrefix(strings.TrimSuffix(t, "}"), "{")
	t = strings.ReplaceAll(t, "-", "")
	if len(t) != 32 {
		return "", errFam(FamUUID)
	}
	if _, err := hex.DecodeString(t); err != nil {
		return "", errFam(FamUUID)
	}
	return t[0:8] + "-" + t[8:12] + "-" + t[12:16] + "-" + t[16:20] + "-" + t[20:], nil
}

// canonJSON writes a JSON value with the keys of every object sorted by byte order, no spaces, strings re-escaped by encoding/json and numbers in the canonical
// decimal form. Duplicate keys: the last one wins, as jsonb does.
func canonJSON(s string) (string, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", errFam(FamJSON)
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errFam(FamJSON)
	}
	var buf bytes.Buffer
	if err := writeJSON(&buf, v); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func writeJSON(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		d, err := canonDecimal(string(x))
		if err != nil {
			return errFam(FamJSON)
		}
		buf.WriteString(d)
	case string:
		b, err := json.Marshal(x)
		if err != nil {
			return errFam(FamJSON)
		}
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeJSON(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeJSON(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		return errFam(FamJSON)
	}
	return nil
}
