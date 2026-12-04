package config

import "testing"

func TestValidatePPOffice(t *testing.T) {
	for _, tc := range []struct {
		url, secret, key string
		ok               bool
	}{
		{"", "", "", true},
		{"http://localhost:8787", "s", "k", true},
		{"http://localhost:8787", "", "k", false},
		{"", "s", "k", false},
		{"http://localhost:8787/office", "s", "k", false},
		{"localhost:8787", "s", "k", false},
	} {
		c := &Config{PPOfficeURL: tc.url, PPOfficeSecret: tc.secret, PPOfficeAPIKey: tc.key}
		if err := c.validatePPOffice(); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
