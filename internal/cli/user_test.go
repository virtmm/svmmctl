package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/virtmm/svmmctl/internal/cli"
)

func TestUserPassword(t *testing.T) {
	for stdin, want := range map[string]string{
		"s3cret\n":       "s3cret",
		"s3cret\r\n":     "s3cret",
		"no newline":     "no newline",
		" a\"b<&>\\ñ \n": " a\"b<&>\\ñ ",
	} {
		var got map[string]any
		getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "PATCH" || r.URL.EscapedPath() != "/api/v1/users/a%3Fb" {
				t.Errorf("%s %s", r.Method, r.URL.EscapedPath())
			}
			json.NewDecoder(r.Body).Decode(&got)
			io.WriteString(w, `{"user":{"username":"a?b"}}`)
		})
		code, out, errs := run(t, getenv, stdin, "user", "password", "a?b")
		if code != 0 || out != "password of a?b changed\n" || errs != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errs)
		}
		// Only the password: anything else would change the user's roles or clusters.
		if len(got) != 1 || got["password"] != want {
			t.Fatalf("sent %v, want %q", got, want)
		}
		if _, out, _ := run(t, getenv, stdin, "-o", "json", "user", "password", "a?b"); out != "{\"user\":{\"username\":\"a?b\"}}\n" {
			t.Fatalf("json: %q", out)
		}
	}
}

func TestUserPasswordSendsNothingWhenItIsWrong(t *testing.T) {
	getenv := env(t, func(http.ResponseWriter, *http.Request) { t.Error("a request was sent") })
	for _, c := range []struct {
		stdin string
		args  []string
	}{
		{"", []string{"user", "password", "ann"}},
		{"\n", []string{"user", "password", "ann"}},
		{"one\ntwo\n", []string{"user", "password", "ann"}},
		{"caf\xe9\n", []string{"user", "password", "ann"}},
		{"s3cret\n", []string{"user"}},
		{"s3cret\n", []string{"user", "password"}},
		{"s3cret\n", []string{"user", "password", ""}},
		{"s3cret\n", []string{"user", "password", "ann", "s3cret"}},
		{"s3cret\n", []string{"user", "nope", "ann"}},
	} {
		code, out, errs := run(t, getenv, c.stdin, c.args...)
		if code != 2 || strings.Contains(out+errs, "s3cret") {
			t.Errorf("%q %v: code=%d out=%q err=%q", c.stdin, c.args, code, out, errs)
		}
	}
}

func TestUserPasswordRefusesATerminal(t *testing.T) {
	// A character device, as a terminal is.
	tty, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	var errb strings.Builder
	code := cli.Run([]string{"user", "password", "ann"}, tty, io.Discard, &errb, func(string) string { return "" })
	if code != 2 || !strings.Contains(errb.String(), "not from a terminal") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}

func TestUserPasswordShowsTheServersError(t *testing.T) {
	getenv := env(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, `{"error":{"code":"forbidden","message":"Admin only."}}`)
	})
	if code, out, errs := run(t, getenv, "s3cret\n", "user", "password", "ann"); code != 1 || out != "" || !strings.Contains(errs, "Admin only.") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
}
