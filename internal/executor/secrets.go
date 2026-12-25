package executor

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var secretKey = regexp.MustCompile(`\A[A-Za-z0-9._/-]+\z`)

// LoadSecrets reads the secrets file (executor.md, Secrets). An empty path means no file and
// gives an empty map. Errors never contain a value.
func LoadSecrets(path string) (map[string]string, error) {
	if path == "" {
		return map[string]string{}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("secrets file: %w", err)
	}
	defer func() { _ = f.Close() }()
	m, err := ParseSecrets(f)
	if err != nil {
		return nil, fmt.Errorf("secrets file %s: %w", path, err)
	}
	return m, nil
}

// ParseSecrets parses key=value lines. A line is split on its first "="; the key is trimmed and
// must match [A-Za-z0-9._/-]+; the value is the rest of the line as is, without a trailing \r.
// Blank lines and lines starting with "#" are skipped. A duplicate key or a non-empty line
// without "=" is an error naming the line (and key), never a value.
func ParseSecrets(r io.Reader) (map[string]string, error) {
	secrets := map[string]string{}
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if line == "" && err != nil {
			return secrets, nil
		}
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")
		if perr := parseSecretLine(secrets, line, n); perr != nil {
			return nil, perr
		}
		if err != nil {
			return secrets, nil
		}
	}
}

func parseSecretLine(secrets map[string]string, line string, n int) error {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return nil
	}
	k, v, ok := strings.Cut(line, "=")
	if !ok {
		return fmt.Errorf("line %d: missing '='", n)
	}
	k = strings.TrimSpace(k)
	if !secretKey.MatchString(k) {
		return fmt.Errorf("line %d: invalid key %q (want [A-Za-z0-9._/-]+)", n, k)
	}
	if _, dup := secrets[k]; dup {
		return fmt.Errorf("line %d: duplicate key %q", n, k)
	}
	secrets[k] = v
	return nil
}
