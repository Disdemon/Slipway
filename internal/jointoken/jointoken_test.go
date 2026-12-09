package jointoken

import (
	"strings"
	"testing"
)

const fp = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestRoundTrip(t *testing.T) {
	tok, err := Generate(fp)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse("  " + tok.String() + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if got != tok {
		t.Fatalf("Parse = %+v, want %+v", got, tok)
	}
}

func TestParseRejects(t *testing.T) {
	tok, err := Generate(fp)
	if err != nil {
		t.Fatal(err)
	}
	good := tok.String()
	parts := strings.Split(good, ".")
	for name, s := range map[string]string{
		"empty":         "",
		"wrong prefix":  "sj2" + good[3:],
		"too few parts": strings.Join(parts[:3], "."),
		"short id":      strings.Join([]string{parts[0], "abcd", parts[2], parts[3]}, "."),
		"short secret":  strings.Join([]string{parts[0], parts[1], "abc", parts[3]}, "."),
		"bad ca hash":   strings.Join([]string{parts[0], parts[1], parts[2], "zz"}, "."),
	} {
		if _, err := Parse(s); err != ErrMalformed {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
}

func TestSecretMatches(t *testing.T) {
	a, _ := Generate(fp)
	b, _ := Generate(fp)
	hash := HashSecret(a.Secret)
	if !SecretMatches(hash, a.Secret) {
		t.Fatal("secret does not match its own hash")
	}
	if SecretMatches(hash, b.Secret) {
		t.Fatal("a different secret matched")
	}
}
