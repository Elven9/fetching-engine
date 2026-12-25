package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func parse(t *testing.T, s string) map[string]string {
	t.Helper()
	m, err := ParseSecrets(strings.NewReader(s))
	if err != nil {
		t.Fatalf("ParseSecrets: %v", err)
	}
	return m
}

func parseErr(t *testing.T, s string) error {
	t.Helper()
	_, err := ParseSecrets(strings.NewReader(s))
	if err == nil {
		t.Fatal("ParseSecrets succeeded")
	}
	return err
}

func TestSecretLineSplitsOnFirstEquals(t *testing.T) {
	m := parse(t, "mops/jsessionid=ABCD1234==\n")
	if m["mops/jsessionid"] != "ABCD1234==" {
		t.Fatalf("got %q", m["mops/jsessionid"])
	}
}

func TestSecretKeyIsTrimmed(t *testing.T) {
	m := parse(t, "  a.b  =v")
	if v, ok := m["a.b"]; !ok || v != "v" {
		t.Fatalf("map = %v", m)
	}
}

func TestSecretValueIsKeptAsIs(t *testing.T) {
	m := parse(t, "k= \"quoted $HOME\\n\" ")
	if m["k"] != " \"quoted $HOME\\n\" " {
		t.Fatalf("got %q", m["k"])
	}
}

func TestSecretTrailingCRIsDropped(t *testing.T) {
	m := parse(t, "a=1\r\nb=2\r")
	if m["a"] != "1" || m["b"] != "2" {
		t.Fatalf("map = %q", m)
	}
}

func TestSecretEmptyValueIsAllowed(t *testing.T) {
	m := parse(t, "k=")
	if v, ok := m["k"]; !ok || v != "" {
		t.Fatalf("map = %q", m)
	}
}

func TestBlankAndCommentLinesAreSkipped(t *testing.T) {
	m := parse(t, "# fetch-engine secrets\n\n   \n\t# indented=comment\na=1\n")
	if len(m) != 1 || m["a"] != "1" {
		t.Fatalf("map = %q", m)
	}
}

func TestLastLineWithoutNewlineIsRead(t *testing.T) {
	if m := parse(t, "a=1\nb=2"); m["b"] != "2" {
		t.Fatalf("map = %q", m)
	}
}

func TestDuplicateSecretKeyFailsNamingLineAndKey(t *testing.T) {
	err := parseErr(t, "a=secret1\na=secret2\n")
	if !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), `"a"`) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "secret1") || strings.Contains(err.Error(), "secret2") {
		t.Fatalf("err shows a value: %v", err)
	}
}

func TestSecretLineWithoutEqualsFailsNamingLine(t *testing.T) {
	err := parseErr(t, "a=1\n\nhunter2\n")
	if !strings.Contains(err.Error(), "line 3") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
}

func TestInvalidSecretKeyFails(t *testing.T) {
	for _, line := range []string{"=v", "bad key=v", "k$y=v"} {
		err := parseErr(t, line)
		if !strings.Contains(err.Error(), "line 1") {
			t.Errorf("%q: err = %v", line, err)
		}
	}
}

func TestEmptySecretsPathIsNoFile(t *testing.T) {
	m, err := LoadSecrets("")
	if err != nil || m == nil || len(m) != 0 {
		t.Fatalf("m=%v err=%v", m, err)
	}
}

func TestSecretsFileIsLoaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.env")
	if err := os.WriteFile(path, []byte("mops/token=eyJ=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadSecrets(path)
	if err != nil || m["mops/token"] != "eyJ=" {
		t.Fatalf("m=%v err=%v", m, err)
	}
}

func TestMissingSecretsFileFails(t *testing.T) {
	if _, err := LoadSecrets(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("LoadSecrets succeeded")
	}
}
