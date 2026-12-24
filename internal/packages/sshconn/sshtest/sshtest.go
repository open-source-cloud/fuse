// Package sshtest runs an SSH server on loopback for tests: password and public key sign in, the
// sftp subsystem over the local disk, and exec requests answered by a handler.
package sshtest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/pkg/sftp"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// Sign in data of the test server
const (
	User     = "robot"
	Password = "correct horse"
)

// ExecHandler answers one exec request and returns its exit code. ctx ends with the connection.
type ExecHandler func(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) uint32

// Server is a running test server
type Server struct {
	Host    string
	Port    int
	HostKey ssh.PublicKey
	// ClientKey is a private key the server accepts, in PEM form
	ClientKey string
}

// AllowLoopback are the connection options that let a test reach the server
func AllowLoopback() sshconn.Options {
	return sshconn.Options{AllowedPrivateNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
}

// Start runs a server until the test ends. exec may be nil.
func Start(t *testing.T, exec ExecHandler) *Server {
	t.Helper()
	hostSigner, _ := newKey(t)
	clientSigner, clientPEM := newKey(t)

	config := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if c.User() == User && string(password) == Password {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() == User && ssh.FingerprintSHA256(key) == ssh.FingerprintSHA256(clientSigner.PublicKey()) {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
	}
	config.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn, config, exec)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return &Server{Host: "127.0.0.1", Port: addr.Port, HostKey: hostSigner.PublicKey(), ClientKey: clientPEM}
}

// Input returns the connection inputs for the server, with more merged over them. A nil value
// removes an input.
func (s *Server) Input(more map[string]any) map[string]any {
	in := map[string]any{
		"host": s.Host, "port": s.Port, "username": User, "hostKey": string(ssh.MarshalAuthorizedKey(s.HostKey)),
		"password": secrets.NewSecretValue(Password),
	}
	for k, v := range more {
		if v == nil {
			delete(in, k)
			continue
		}
		in[k] = v
	}
	return in
}

func newKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(private)
	require.NoError(t, err)
	block, err := ssh.MarshalPrivateKey(private, "")
	require.NoError(t, err)
	return signer, string(pem.EncodeToMemory(block))
}

func serve(conn net.Conn, config *ssh.ServerConfig, exec ExecHandler) {
	defer func() { _ = conn.Close() }()
	_, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		channel, sessionRequests, err := newChannel.Accept()
		if err != nil {
			return
		}
		go session(ctx, channel, sessionRequests, exec)
	}
}

func session(ctx context.Context, channel ssh.Channel, requests <-chan *ssh.Request, exec ExecHandler) {
	for req := range requests {
		var payload struct{ Value string }
		_ = ssh.Unmarshal(req.Payload, &payload)
		switch {
		case req.Type == "subsystem" && payload.Value == "sftp":
			_ = req.Reply(true, nil)
			go func() {
				defer func() { _ = channel.Close() }()
				if server, err := sftp.NewServer(channel); err == nil {
					_ = server.Serve()
				}
			}()
		case req.Type == "exec" && exec != nil:
			_ = req.Reply(true, nil)
			go func() {
				defer func() { _ = channel.Close() }()
				code := exec(ctx, payload.Value, channel, channel, channel.Stderr())
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
			}()
		default:
			_ = req.Reply(false, nil)
		}
	}
}
