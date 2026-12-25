package numbering_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/scheme/schemetest"
)

func TestValidateKey(t *testing.T) {
	tests := map[string]bool{"6083": true, "ab": true, "a": true, strings.Repeat("a", 16): true,
		strings.Repeat("a", 17): false, "": false, "Ab": false, "a-b": false, "a_b": false}
	for k, ok := range tests {
		if (numbering.ValidateKey(k) == nil) != ok {
			t.Errorf("ValidateKey(%q) want ok=%v", k, ok)
		}
	}
}

func TestValidatePrefix(t *testing.T) {
	tests := map[string]bool{"6083-23": true, "ab": true, "Ab-Cd": true, "a": false, "": false, "-ab": false,
		"ab-": false, "a--b": false, "a_b": false, strings.Repeat("a", 40): true, strings.Repeat("a", 41): false}
	for p, ok := range tests {
		if (numbering.ValidatePrefix(p) == nil) != ok {
			t.Errorf("ValidatePrefix(%q) want ok=%v", p, ok)
		}
	}
	d := numbering.DefaultPrefix(strings.Repeat("a", 16), strings.Repeat("b", 16))
	if len(d) != 33 || numbering.ValidatePrefix(d) != nil {
		t.Fatalf("default prefix %q", d)
	}
}

type proj struct {
	id, scheme string
	alias      bool
}

func lookupFrom(m map[string]proj) numbering.PrefixLookup {
	return func(_ context.Context, p string) (numbering.PrefixHit, bool, error) {
		v, ok := m[p]
		return numbering.PrefixHit{ProjectID: v.id, Scheme: v.scheme, Alias: v.alias}, ok, nil
	}
}

func TestSplitPartNumber(t *testing.T) {
	reg := scheme.Default()
	if err := schemetest.Register(reg); err != nil {
		t.Fatal(err)
	}
	prefixes := map[string]proj{
		"6083-23": {"p1", "xxyy", false},
		"ab":      {"p2", "xxyy", false},
		"ab-cd":   {"p3", "xxyy", false},
		"old-pfx": {"p1", "xxyy", true},
		"ser-1":   {"p4", "serial", false},
	}
	tests := []struct {
		in      string
		project string
		prefix  string
		code    string
		alias   bool
		known   bool
		err     error
	}{
		{"6083-23-P-0401", "p1", "6083-23", "P-0401", false, true, nil},
		{"6083-23-p-0401", "p1", "6083-23", "P-0401", false, true, nil}, // normalized
		{"6083-23-A-0000", "p1", "6083-23", "A-0000", false, true, nil},
		{"ab-cd-P-0401", "p3", "ab-cd", "P-0401", false, true, nil}, // longest wins
		{"ab-P-0401", "p2", "ab", "P-0401", false, true, nil},
		{"AB-CD-P-0401", "p3", "AB-CD", "P-0401", false, true, nil}, // case-insensitive prefix
		{"OLD-pfx-P-0001", "p1", "OLD-pfx", "P-0001", true, true, nil},
		{"ser-1-000123", "p4", "ser-1", "000123", false, false, nil},
		{"ser-1-P-0401", "", "", "", false, false, numbering.ErrNoMatch}, // serial can't parse
		{"ab-cd-000001", "", "", "", false, false, numbering.ErrNoMatch}, // ab-cd is xxyy; ab rest "cd-000001" no
		{"zz-P-0401", "", "", "", false, false, numbering.ErrNoMatch},
		{"P-0401", "", "", "", false, false, numbering.ErrNoMatch},
		{"ab-", "", "", "", false, false, numbering.ErrNoMatch},
		{"6083_23-P-0401", "", "", "", false, false, numbering.ErrInvalidChars},
		{"6083 23-P-0401", "", "", "", false, false, numbering.ErrInvalidChars},
		{"", "", "", "", false, false, numbering.ErrInvalidChars},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := numbering.SplitPartNumber(context.Background(), tt.in, reg, lookupFrom(prefixes))
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
			if tt.err != nil {
				return
			}
			if got.ProjectID != tt.project || got.Prefix != tt.prefix || got.Parsed.Code != tt.code ||
				got.Alias != tt.alias || got.Parsed.TypeKnown != tt.known {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestSplitLookupErrorAndUnknownScheme(t *testing.T) {
	boom := errors.New("db down")
	_, err := numbering.SplitPartNumber(context.Background(), "ab-P-0401", scheme.Default(),
		func(context.Context, string) (numbering.PrefixHit, bool, error) {
			return numbering.PrefixHit{}, false, boom
		})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	_, err = numbering.SplitPartNumber(context.Background(), "ab-P-0401", scheme.Default(),
		lookupFrom(map[string]proj{"ab": {"p", "nope", false}}))
	if err == nil || errors.Is(err, numbering.ErrNoMatch) {
		t.Fatalf("want unregistered scheme error, got %v", err)
	}
}

func TestOrgPrefix(t *testing.T) {
	tests := map[string]bool{"6083": true, "a": true, "Robo-Team": true, strings.Repeat("a", 23): true,
		"": false, strings.Repeat("a", 24): false, "-a": false, "a-": false, "a--b": false, "a b": false, "a_b": false, "é": false}
	for p, ok := range tests {
		if (numbering.ValidateOrgPrefix(p) == nil) != ok {
			t.Errorf("ValidateOrgPrefix(%q) want ok=%v", p, ok)
		}
	}
	if got := numbering.DefaultOrgPrefix("robo1"); got != "ROBO1" {
		t.Errorf("DefaultOrgPrefix = %q", got)
	}
	// The project key is uppercased; the org prefix keeps its case.
	if got := numbering.DefaultPrefix("Robo", "26a"); got != "Robo-26A" {
		t.Errorf("DefaultPrefix = %q", got)
	}
	// The longest org prefix and project key still fit in a project prefix.
	long := numbering.DefaultPrefix(strings.Repeat("a", 23), strings.Repeat("b", 16))
	if numbering.ValidatePrefix(long) != nil {
		t.Errorf("default prefix %q is invalid", long)
	}
}
