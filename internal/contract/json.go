package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Exact comparison expands a number to all its digits, so a few bytes such as
// 1e1000000 can cost milliseconds. These limits still exceed any float64.
const (
	maxNumberLength   = 128
	maxNumberExponent = 400
)

// CheckJSON rejects duplicate names before a map or struct can hide them.
// It also rejects numbers that are expensive to compare exactly.
func CheckJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("invalid UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := checkValue(d); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}

func checkValue(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	if n, ok := token.(json.Number); ok {
		return checkNumber(string(n))
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if token == json.Delim('{') {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return fmt.Errorf("expected object key")
			}
			if seen[name] {
				return fmt.Errorf("duplicate JSON key %q", name)
			}
			seen[name] = true
		}
		if err := checkValue(d); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func checkNumber(n string) error {
	if len(n) > maxNumberLength {
		return fmt.Errorf("number too long")
	}
	if i := strings.IndexAny(n, "eE"); i >= 0 {
		exponent, err := strconv.Atoi(n[i+1:])
		if err != nil || exponent < -maxNumberExponent || exponent > maxNumberExponent {
			return fmt.Errorf("number exponent out of range")
		}
	}
	return nil
}
