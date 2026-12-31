package contract

import (
	"strings"
	"testing"
)

func TestCheckJSONNumbers(t *testing.T) {
	for n, ok := range map[string]bool{
		"0":                             true,
		"-12.50":                        true,
		"9007199254740993":              true,
		"1e400":                         true,
		"1E-400":                        true,
		"1e+400":                        true,
		strings.Repeat("9", 128):        true,
		"1e401":                         false,
		"1e-401":                        false,
		"1e1000000":                     false,
		"1e99999999999999999999":        false,
		strings.Repeat("9", 129):        false,
		"0." + strings.Repeat("1", 200): false,
	} {
		for _, raw := range []string{n, `{"a":[1,{"b":` + n + `}]}`} {
			if err := CheckJSON([]byte(raw)); (err == nil) != ok {
				t.Errorf("%.40s: %v", raw, err)
			}
		}
	}
	if err := CheckJSON([]byte(`{"text":"1e1000000"}`)); err != nil {
		t.Error("string rejected as a number:", err)
	}
}
