package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A token file that group or other can read is a warning on stderr, never the token itself.
func TestTokenFileModeWarning(t *testing.T) {
	good := psEnv(t)
	tok := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tok, []byte("tok\n"), 0o600)
	getenv := func(k string) string {
		switch k {
		case "SVMM_TOKEN":
			return ""
		case "SVMM_TOKEN_FILE":
			return tok
		}
		return good(k)
	}
	if code, _, errs := psRun(getenv, "whoami"); code != 0 || strings.Contains(errs, "warning") {
		t.Fatalf("0600: code=%d err=%q", code, errs)
	}
	os.Chmod(tok, 0o644)
	code, _, errs := psRun(getenv, "whoami")
	if code != 0 || !strings.Contains(errs, "readable by group or other") || strings.Contains(errs, "tok\n") {
		t.Fatalf("0644: code=%d err=%q", code, errs)
	}
}
