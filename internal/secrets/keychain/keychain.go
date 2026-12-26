// Package keychain keeps secrets in the login keychain of macOS through
// /usr/bin/security, Apple's own tool.
//
// The keychain remembers which program may read an item without asking.
// LowMail is not signed with a developer certificate, so each version would be
// another program to macOS and every update would ask for the keychain password
// again, once for each secret. Items that the security tool creates belong to
// it, whatever version of LowMail runs it.
//
// The versions up to 0.3.0 created their items themselves. The first time one
// is read, macOS says that "security" wants to use the information stored in
// "LowMail" and asks for the password of the login keychain, once for each
// item. The item is then created again through the tool, and macOS does not ask
// any more.
package keychain

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// ErrNotFound reports that the keychain has no such item.
var ErrNotFound = errors.New("not in the keychain")

// MaxSecret is the longest secret that Set takes, in bytes. The security tool
// reads its commands in lines of 4096.
const MaxSecret = 2048

// Exit codes of the security tool.
const (
	codeNotFound  = 44  // errSecItemNotFound
	codeCancelled = 128 // errSecUserCanceled
)

// comment marks the items created here.
const comment = "Saved by LowMail"

// Prefixes of encoded secrets, those of github.com/zalando/go-keyring.
const (
	prefixBase64 = "go-keyring-base64:"
	prefixHex    = "go-keyring-encoded:"
)

// How long a command may take. Reading waits for the user, who may have to
// find the keychain password first.
const (
	readTimeout  = 10 * time.Minute
	otherTimeout = time.Minute
)

// runner runs the security tool with a standard input and returns what it wrote
// and its exit code. err means that it could not run.
type runner func(ctx context.Context, stdin string, args ...string) (stdout, stderr string, code int, err error)

// Keychain is the generic passwords of one service; the account names tell
// them apart.
type Keychain struct {
	service string
	run     runner
}

// New returns the items of service.
func New(service string) *Keychain { return &Keychain{service: service, run: security} }

func security(ctx context.Context, stdin string, args ...string) (string, string, int, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "/usr/bin/security", args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), 0, err
}

type state int

const (
	absent state = iota
	foreign
	ours
)

// find looks for the item of account, and reads its secret if asked to; only
// that can make macOS ask the user.
func (k *Keychain) find(account string, read bool) (secret string, s state, err error) {
	args := []string{"find-generic-password", "-s", k.service, "-a", account}
	timeout := otherTimeout
	if read {
		args = append(args, "-g")
		timeout = readTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stdout, stderr, code, err := k.run(ctx, "", args...)
	switch {
	case err != nil:
		return "", absent, err
	case code == codeNotFound:
		return "", absent, ErrNotFound
	case code == codeCancelled:
		return "", absent, errors.New("access to the keychain was refused")
	case code != 0:
		return "", absent, failure(code, stderr)
	}
	s = foreign
	if strings.Contains(stdout, `"icmt"<blob>="`+comment+`"`) {
		s = ours
	}
	if read {
		if secret, err = parsePassword(stderr); err == nil {
			secret, err = decode(secret)
		}
	}
	return secret, s, err
}

// Get returns the secret of account, or ErrNotFound.
func (k *Keychain) Get(account string) (string, error) {
	secret, s, err := k.find(account, true)
	if err != nil {
		return "", err
	}
	if s == foreign {
		// Best effort: while the old item is there, macOS asks again next time.
		// If ours cannot be added after it is gone, the user signs in again.
		_ = k.replace(account, secret)
	}
	return secret, nil
}

// Has reports whether the keychain has an item for account.
func (k *Keychain) Has(account string) (bool, error) {
	_, s, err := k.find(account, false)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return s != absent, err
}

// Set stores secret for account.
func (k *Keychain) Set(account, secret string) error {
	_, s, err := k.find(account, false)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if s == foreign {
		return k.replace(account, secret)
	}
	return k.add(account, secret)
}

// Delete removes the item of account, if any.
func (k *Keychain) Delete(account string) error {
	ctx, cancel := context.WithTimeout(context.Background(), otherTimeout)
	defer cancel()
	_, stderr, code, err := k.run(ctx, "", "delete-generic-password", "-s", k.service, "-a", account)
	if err != nil || code == 0 || code == codeNotFound {
		return err
	}
	return failure(code, stderr)
}

// replace deletes the item another program created and creates ours: changing
// it in place would leave it with its owner, and macOS would ask the user.
func (k *Keychain) replace(account, secret string) error {
	if _, err := addCommand(k.service, account, secret); err != nil {
		return err
	}
	if err := k.Delete(account); err != nil {
		return err
	}
	if err := k.add(account, secret); err == nil {
		return nil
	}
	// The old item is gone, so the secret would be lost: try once more.
	return k.add(account, secret)
}

// add creates or updates our item. The secret goes through the standard input:
// other users can see the arguments of a process.
func (k *Keychain) add(account, secret string) error {
	command, err := addCommand(k.service, account, secret)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), otherTimeout)
	defer cancel()
	_, stderr, code, err := k.run(ctx, command, "-i")
	if err != nil {
		return err
	}
	if code != 0 {
		return failure(code, stderr)
	}
	// Reading commands from its input, the tool may report success for one
	// that failed.
	if got, _, err := k.find(account, true); err != nil || got != secret {
		return errors.Join(fmt.Errorf("the keychain did not keep the item: %.200s", strings.TrimSpace(stderr)), err)
	}
	return nil
}

// addCommand is the line that makes the security tool create or update an item.
func addCommand(service, account, secret string) (string, error) {
	if len(secret) > MaxSecret {
		return "", errors.New("the secret is too long for the keychain")
	}
	for _, name := range []string{service, account} {
		if name == "" || !plain(name) {
			return "", fmt.Errorf("%q cannot name an item", name)
		}
	}
	return fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -j \"%s\" -w \"%s\"\n", service, account, comment, encode(secret)), nil
}

// plain reports whether s may stand between quotes in a command.
func plain(s string) bool {
	for _, c := range []byte(s) {
		if c < ' ' || c > '~' || c == '"' || c == '\'' || c == '\\' {
			return false
		}
	}
	return true
}

func encode(secret string) string {
	if secret != "" && plain(secret) && !strings.HasPrefix(secret, prefixBase64) && !strings.HasPrefix(secret, prefixHex) {
		return secret
	}
	return prefixBase64 + base64.StdEncoding.EncodeToString([]byte(secret))
}

func decode(value string) (string, error) {
	var b []byte
	var err error
	if text, ok := strings.CutPrefix(value, prefixBase64); ok {
		b, err = base64.StdEncoding.DecodeString(text)
	} else if text, ok := strings.CutPrefix(value, prefixHex); ok {
		b, err = hex.DecodeString(text)
	} else {
		return value, nil
	}
	return string(b), err
}

var octal = regexp.MustCompile(`\\[0-3][0-7]{2}`)

// parsePassword reads the line that `find-generic-password -g` writes to its
// standard error: `password: "text"` for printable ASCII, else
// `password: 0x68C3A9  "h\303\251"`, and nothing after the colon when empty.
func parsePassword(stderr string) (string, error) {
	for line := range strings.Lines(stderr) {
		value, ok := strings.CutPrefix(line, "password:")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if digits, ok := strings.CutPrefix(value, "0x"); ok {
			digits, _, _ = strings.Cut(digits, " ")
			b, err := hex.DecodeString(digits)
			return string(b), err
		}
		if value == "" {
			return "", nil
		}
		text, ok := strings.CutPrefix(value, `"`)
		if text, ok2 := strings.CutSuffix(text, `"`); ok && ok2 {
			return octal.ReplaceAllStringFunc(text, func(s string) string {
				return string([]byte{(s[1]-'0')<<6 | (s[2]-'0')<<3 | (s[3] - '0')})
			}), nil
		}
		return "", errors.New("the keychain answered something else")
	}
	return "", errors.New("the keychain did not give the secret")
}

func failure(code int, stderr string) error {
	return fmt.Errorf("security failed with code %d: %.200s", code, strings.TrimSpace(stderr))
}
