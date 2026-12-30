package reviewgates

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

var errNamedTwice = errors.New("an object names a field twice")

// NamedOnce refuses a JSON value in which an object, at any depth, names a
// field twice. Go's decoder keeps the last of the two without an error, so
// a second accounts would replace the first and read as the person's word.
// Two names are the same when the decoder binds them to the same field: the
// decoded names are compared after its own letter folding (foldRune). An
// object that no reader looks into counts too. raw is a value that
// json.Unmarshal has accepted.
func NamedOnce(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return namedOnce(dec)
}

func namedOnce(dec *json.Decoder) error {
	open, err := dec.Token()
	if err != nil {
		return err
	}
	if _, nested := open.(json.Delim); !nested {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if open == json.Delim('{') {
			name, err := dec.Token()
			if err != nil {
				return err
			}
			folded := strings.Map(foldRune, name.(string))
			if seen[folded] {
				return errNamedTwice
			}
			seen[folded] = true
		}
		if err := namedOnce(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

// foldRune is encoding/json's folding of a field name: the smallest rune
// that differs from r only in letter case. It folds more than upper and
// lower case: U+017F (long s) with s, U+212A (the Kelvin sign) with k.
func foldRune(r rune) rune {
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}
