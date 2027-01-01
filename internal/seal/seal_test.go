package seal

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSealAndWrap(t *testing.T) {
	master, _ := NewKey()
	data, _ := NewKey()
	wrapped := Wrap(master, data, "project:p1")
	got, err := Unwrap(master, wrapped, "project:p1")
	if err != nil || !Equal(got, data) {
		t.Fatalf("unwrap: %v", err)
	}
	if _, err := Unwrap(master, wrapped, "project:p2"); err == nil {
		t.Error("a data key opened for another scope")
	}
	other, _ := NewKey()
	if _, err := Unwrap(other, wrapped, "project:p1"); err == nil {
		t.Error("another master key opened the data key")
	}

	box := NewBox(data)
	v := box.Seal("services.secrets", []byte(`{"API_KEY":"s3cret"}`))
	if !IsSealed(v) || strings.Contains(v, "s3cret") {
		t.Fatalf("sealed = %q", v)
	}
	if v2 := box.Seal("services.secrets", []byte(`{"API_KEY":"s3cret"}`)); v2 == v {
		t.Error("sealing twice gave the same value")
	}
	if plain, err := box.Open("services.secrets", v); err != nil || string(plain) != `{"API_KEY":"s3cret"}` {
		t.Fatalf("open: %q, %v", plain, err)
	}
	if _, err := box.Open("users.totp_secret", v); err == nil {
		t.Error("a value opened under another label")
	}
	if _, err := NewBox(other).Open("services.secrets", v); err == nil {
		t.Error("another data key opened the value")
	}
	if _, err := box.Open("services.secrets", v[:len(v)-2]+"AA"); err == nil {
		t.Error("a changed value opened")
	}
	if _, err := box.Open("x", "plain"); err == nil || IsSealed("plain") {
		t.Error("plain text opened")
	}
}

func TestKeyFile(t *testing.T) {
	k, _ := NewKey()
	path := filepath.Join(t.TempDir(), "etc", "master.key")
	if err := WriteFile(path, k); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFile(path)
	if err != nil || !Equal(got, k) || got.ID() != k.ID() || len(k.ID()) != 16 {
		t.Fatalf("read: %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("mode %v", st.Mode().Perm())
		}
	}
	if _, err := ParseFile([]byte("dokforge-master-key-v1\nAAAA\n")); err == nil {
		t.Error("a short key parsed")
	}
	if _, err := ParseFile([]byte("hello")); err == nil {
		t.Error("junk parsed")
	}
}
