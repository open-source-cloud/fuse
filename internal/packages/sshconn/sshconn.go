// Package sshconn opens the SSH connections of the sftp and ssh packages (ADR-0043), so both
// follow the same rules: the server's host key must be known, credentials come only from the
// secret store, and only public addresses are dialed unless the operator allows a network.
package sshconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/open-source-cloud/fuse/pkg/browser"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/crypto/ssh"
)

const (
	defaultPort      = 22
	handshakeTimeout = 20 * time.Second
	fingerprintStart = "SHA256:"
)

var (
	// ErrHostRequired is returned when the host input is empty
	ErrHostRequired = errors.New("host is required")
	// ErrBadPort is returned for a port outside 1 to 65535
	ErrBadPort = errors.New("port must be between 1 and 65535")
	// ErrUsernameRequired is returned when the username input is empty
	ErrUsernameRequired = errors.New("username is required")
	// ErrHostKeyRequired is returned when a node does not say which host key it expects
	ErrHostKeyRequired = errors.New("hostKey is required: set the server's public host key " +
		"(a line from ssh-keyscan) or its SHA256 fingerprint, after checking it with the server's owner")
	// ErrBadHostKey is returned when the hostKey input cannot be read
	ErrBadHostKey = errors.New("hostKey is not a public key or a SHA256 fingerprint")
	// ErrHostKeyMismatch is returned when the server shows another host key
	ErrHostKeyMismatch = errors.New("the server's host key is not the expected one")
	// ErrNoAuth is returned when a node has neither a password nor a private key
	ErrNoAuth = errors.New("password or privateKey is required: map it from a credential")
	// ErrNotFromStore is returned when a credential input is a literal or flow data
	ErrNotFromStore = errors.New("must come from the secret store: map it with source credential or secret")
	// ErrAddressBlocked is returned when the host resolves to an address the engine may not reach
	ErrAddressBlocked = errors.New("address is not public (see SSH_ALLOWED_PRIVATE_NETWORKS)")
)

// CredentialInputs are the inputs that only accept values from the secret store
var CredentialInputs = []string{"password", "privateKey", "passphrase"}

// Options are the server settings for outgoing SSH connections. The zero value only dials public
// addresses.
type Options struct {
	// AllowedPrivateNetworks are the non-public networks a node may connect to.
	AllowedPrivateNetworks []netip.Prefix
}

// Params are the connection inputs shared by every function that connects over SSH.
func Params() []workflow.ParameterSchema {
	param := func(name, typ, description string, required bool, def any) workflow.ParameterSchema {
		return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Required: required, Default: def}
	}
	return []workflow.ParameterSchema{
		param("host", "string", "Server name or address", true, nil),
		param("port", "int", "Server port (default 22)", false, defaultPort),
		param("username", "string", "User to sign in as", true, nil),
		param("hostKey", "string", "The server's public host key (a line from ssh-keyscan) or its SHA256 fingerprint. One per line when there are several", true, nil),
		param("password", "string", "Password. Only from a credential or secret", false, nil),
		param("privateKey", "string", "Private key in PEM or OpenSSH format. Only from a credential or secret", false, nil),
		param("passphrase", "string", "Passphrase of the private key. Only from a credential or secret", false, nil),
	}
}

// Target is the server a node connects to
type Target struct {
	Host     string
	Port     int
	Username string
}

// Addr returns host:port
func (t Target) Addr() string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

// TargetFrom reads and checks the server inputs of a node.
func TargetFrom(input *workflow.FunctionInput) (Target, error) {
	t := Target{Host: strings.TrimSpace(input.GetStr("host")), Port: defaultPort, Username: input.GetStr("username")}
	if t.Host == "" {
		return t, ErrHostRequired
	}
	if input.Get("port") != nil {
		t.Port = input.GetInt("port")
	}
	if t.Port < 1 || t.Port > 65535 {
		return t, ErrBadPort
	}
	if t.Username == "" {
		return t, ErrUsernameRequired
	}
	return t, nil
}

// Dial connects and signs in with the inputs of a node. The connection closes when ctx ends, so
// a call on it cannot outlive the node's time limit.
func Dial(ctx context.Context, input *workflow.FunctionInput, opts Options) (*ssh.Client, error) {
	target, err := TargetFrom(input)
	if err != nil {
		return nil, err
	}
	keys, err := parseHostKeys(input.GetStr("hostKey"))
	if err != nil {
		return nil, err
	}
	auth, err := authMethods(input)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: handshakeTimeout, Control: opts.control}
	conn, err := dialer.DialContext(ctx, "tcp", target.Addr())
	if err != nil {
		return nil, fmt.Errorf("ssh connect: %w", err)
	}
	// Closing the socket is what unblocks reads and writes of the ssh library.
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	c, chans, reqs, err := ssh.NewClientConn(conn, target.Addr(), &ssh.ClientConfig{
		User:              target.Username,
		Auth:              auth,
		HostKeyCallback:   keys.check,
		HostKeyAlgorithms: keys.algorithms(),
	})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh sign in to %s: %w", target.Addr(), err)
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

// control runs after name resolution on the address the socket is about to use, so a name that
// resolves to an internal address is refused too.
func (o Options) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrAddressBlocked, address)
	}
	addr := ap.Addr().Unmap().WithZone("")
	if browser.IsPublicAddr(addr) {
		return nil
	}
	for _, network := range o.AllowedPrivateNetworks {
		if network.Contains(addr) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrAddressBlocked, addr)
}

// fromStore returns a credential input, and refuses one that did not come from the secret store.
// The engine wraps every value it resolves there in a SecretValue.
func fromStore(input *workflow.FunctionInput, name string) (string, error) {
	switch v := input.Get(name).(type) {
	case nil:
		return "", nil
	case secrets.SecretValue:
		return v.Reveal(), nil
	case string:
		if v == "" {
			return "", nil
		}
	}
	return "", fmt.Errorf("%s %w", name, ErrNotFromStore)
}

func authMethods(input *workflow.FunctionInput) ([]ssh.AuthMethod, error) {
	values := make(map[string]string, len(CredentialInputs))
	for _, name := range CredentialInputs {
		v, err := fromStore(input, name)
		if err != nil {
			return nil, err
		}
		values[name] = v
	}
	var methods []ssh.AuthMethod
	if key := values["privateKey"]; key != "" {
		signer, err := parsePrivateKey(key, values["passphrase"])
		if err != nil {
			return nil, err
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	if password := values["password"]; password != "" {
		methods = append(methods, ssh.Password(password), ssh.KeyboardInteractive(answerWith(password)))
	}
	if len(methods) == 0 {
		return nil, ErrNoAuth
	}
	return methods, nil
}

func parsePrivateKey(key, passphrase string) (ssh.Signer, error) {
	var signer ssh.Signer
	var err error
	if passphrase != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(key), []byte(passphrase))
	} else {
		signer, err = ssh.ParsePrivateKey([]byte(key))
	}
	if err != nil {
		return nil, fmt.Errorf("read privateKey: %w", err)
	}
	return signer, nil
}

// answerWith gives the password to servers that ask for it with a prompt. A prompt that shows
// what is typed is not asking for a password.
func answerWith(password string) ssh.KeyboardInteractiveChallenge {
	return func(_, _ string, questions []string, echos []bool) ([]string, error) {
		answers := make([]string, len(questions))
		for i := range questions {
			if echos[i] {
				return nil, fmt.Errorf("the server asked a question the engine cannot answer: %q", questions[i])
			}
			answers[i] = password
		}
		return answers, nil
	}
}

// hostKeys are the host keys a node accepts
type hostKeys struct {
	keys         []ssh.PublicKey
	fingerprints []string
}

// parseHostKeys reads public keys, known_hosts lines and SHA256 fingerprints, one per line.
func parseHostKeys(text string) (*hostKeys, error) {
	h := &hostKeys{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, fingerprintStart):
			h.fingerprints = append(h.fingerprints, strings.TrimRight(line, "="))
		case strings.HasPrefix(line, "@"):
			// @revoked and @cert-authority lines of known_hosts do not name an accepted key.
			return nil, fmt.Errorf("%w: marker lines are not supported", ErrBadHostKey)
		default:
			// The host names of a known_hosts line are read as options, and ignored.
			key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				return nil, ErrBadHostKey
			}
			h.keys = append(h.keys, key)
		}
	}
	if len(h.keys) == 0 && len(h.fingerprints) == 0 {
		return nil, ErrHostKeyRequired
	}
	return h, nil
}

func (h *hostKeys) check(_ string, _ net.Addr, key ssh.PublicKey) error {
	for _, k := range h.keys {
		if bytes.Equal(k.Marshal(), key.Marshal()) {
			return nil
		}
	}
	shown := ssh.FingerprintSHA256(key)
	for _, f := range h.fingerprints {
		if f == shown {
			return nil
		}
	}
	return fmt.Errorf("%w: it showed %s %s", ErrHostKeyMismatch, key.Type(), shown)
}

// algorithms asks the server for the kinds of key the node knows. A server usually has several
// host keys and would otherwise pick one the node does not list. A fingerprint does not say its
// kind, so with one the library defaults apply.
func (h *hostKeys) algorithms() []string {
	if len(h.fingerprints) > 0 {
		return nil
	}
	out := make([]string, 0, len(h.keys)+1)
	for _, k := range h.keys {
		if k.Type() == ssh.KeyAlgoRSA {
			out = append(out, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
			continue
		}
		out = append(out, k.Type())
	}
	return out
}
