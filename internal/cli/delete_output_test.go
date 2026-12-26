package cli_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/virtmm/svmmctl/internal/cli"
)

// A delete whose answer is lost exits 1 and says why on stderr.
func TestDeleteOutputErrorIsReported(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	psFile(t, dir, "db.yaml")
	if code, _, e := psRun(getenv, "apply", "-f", dir); code != 0 {
		t.Fatalf("apply: %d %s", code, e)
	}
	var errb strings.Builder
	code := cli.Run([]string{"delete", "-f", filepath.Join(dir, "db.yaml")}, strings.NewReader(""), psBrokenPipe{}, &errb, getenv)
	if code != 1 || !strings.Contains(errb.String(), "writing output") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}
