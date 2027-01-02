package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/virtmm/svmmctl/internal/client"
)

// readPassword reads the one line of stdin. Not from a terminal: it would show the password.
func readPassword(stdin io.Reader) (string, error) {
	if f, ok := stdin.(*os.File); ok {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return "", errors.New("user password reads the new password from stdin, not from a terminal: pipe it in")
		}
	}
	b, err := io.ReadAll(stdin)
	if err != nil {
		return "", err
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	switch {
	case password == "":
		return "", errors.New("the password on stdin is empty")
	case strings.ContainsAny(password, "\r\n"):
		return "", errors.New("the password on stdin must be one line")
	case !utf8.ValidString(password):
		// JSON would replace the bytes, and set another password.
		return "", errors.New("the password on stdin is not valid UTF-8")
	}
	return password, nil
}

func userPassword(c *client.Client, stdout io.Writer, output, name, password string) error {
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		return err
	}
	out, err := c.Do("PATCH", "/users/"+url.PathEscape(name), body)
	if err != nil || output == "json" {
		return write(stdout, out, err)
	}
	_, err = fmt.Fprintf(stdout, "password of %s changed\n", name)
	return err
}
