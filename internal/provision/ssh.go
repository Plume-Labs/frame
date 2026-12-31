package provision

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSHClient dials the machine under installation.
type SSHClient interface {
	// Dial opens a session to addr ("host:22") as user, with key.
	//
	// expectedHostKey empty means trust on first use: whatever the machine
	// presents is accepted and captured. Non-empty means the machine must
	// present that key, and a mismatch is refused -- which is what makes the
	// captured value worth capturing.
	//
	// When user is NodeUser and the machine refuses it, the account of
	// earlier installs is tried with the same key and host key.
	Dial(ctx context.Context, addr, user string, key []byte, expectedHostKey string) (Session, error)
}

// Session is an open connection to the machine under installation.
type Session interface {
	HostKey() string                                     // "ssh-ed25519 AAAA..." as seen on connect
	Run(ctx context.Context, cmd string) (string, error) // combined output; for commands whose diagnostics matter
	// Output runs cmd and returns its STANDARD OUTPUT ONLY. Anything the
	// command wrote to stderr goes into the error, never into the result.
	//
	// This exists because Run merges them, and one caller reads a value
	// that has to survive verbatim: the new cluster's kubeconfig. `sudo`
	// writes warnings to stderr while still exiting 0 -- "sudo: unable to
	// resolve host <name>" being the common one on a freshly installed
	// machine -- and merged, that text prepends to the YAML.
	//
	// Measured, both ways, because the guess was wrong in the more
	// dangerous direction:
	//
	//   "sudo: unable to resolve host x: Name or service not known" has a
	//   second colon, so yaml.Unmarshal refuses it ("mapping values are not
	//   allowed in this context") and the cluster's only admin credential
	//   is lost behind an error about indentation.
	//
	//   "sudo: a password is required" has one colon, so it parses
	//   CLEANLY as an extra top-level key, and clientcmd.
	//   RESTConfigFromKubeConfig accepts the whole document without error.
	//   Nothing anywhere reports a problem; a Secret is written holding a
	//   kubeconfig with sudo's complaint inside it.
	//
	// The second case is why stdout has to be separated rather than
	// sanity-checked afterwards.
	Output(ctx context.Context, cmd string) (string, error)
	// RunWithInput is Run with stdin fed from input. It exists for the one
	// value that must reach the machine without appearing on a command
	// line: the k3s join token. A command line is visible in the remote
	// process table and in anything that logs the commands run over this
	// session; stdin is neither.
	RunWithInput(ctx context.Context, cmd string, input []byte) (string, error)
	ReadFile(ctx context.Context, path string) ([]byte, error)
	Close() error
}

// sshClient is the real SSHClient, over golang.org/x/crypto/ssh.
type sshClient struct{}

// NewSSHClient returns the real client, over golang.org/x/crypto/ssh.
func NewSSHClient() SSHClient {
	return sshClient{}
}

func (c sshClient) Dial(ctx context.Context, addr, user string, key []byte, expectedHostKey string) (Session, error) {
	sess, hostKey, err := c.dial(ctx, addr, user, key, expectedHostKey)
	if err == nil {
		return sess, nil
	}
	if user != NodeUser || hostKey == "" {
		return nil, err
	}
	// Pinned to the host key just seen: both attempts must reach one machine.
	legacy, _, legacyErr := c.dial(ctx, addr, legacyNodeUser, key, hostKey)
	if legacyErr != nil {
		return nil, err
	}
	return legacy, nil
}

// dial makes one attempt as user. On failure it still returns the host key
// when the machine presented an acceptable one, which means the connection
// got as far as authentication.
func (sshClient) dial(ctx context.Context, addr, user string, key []byte, expectedHostKey string) (*sshSession, string, error) {
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, "", fmt.Errorf("parsing SSH key: %w", err)
	}

	// Trimmed once so the comparison below is never fooled by whitespace on
	// either side -- the value came from a previous WaitForOurSystem return,
	// which is itself canonicalized, but this must hold regardless of caller.
	wantHostKey := strings.TrimSpace(expectedHostKey)

	var hostKey string
	cfg := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{
			ssh.PublicKeys(signer),
		},
		// Hearthrack cannot know the host key in advance on first contact: baking
		// it into the image would make the image a secret carrier, which the
		// design forbids. So an empty expectedHostKey trusts whatever is
		// presented and captures it. But capturing a value "for pinning" is
		// decoration unless a later call actually checks it -- so once the
		// caller has a key to compare against, a mismatch here aborts the
		// handshake instead of silently reconnecting to whatever answered.
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			presented := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
			if wantHostKey != "" && presented != wantHostKey {
				return fmt.Errorf("host key changed for %s: presented host key %s, expected %s", addr, presented, wantHostKey)
			}
			hostKey = presented
			return nil
		},
		Timeout: 5 * time.Second,
	}

	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, "", err
	}

	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, hostKey, err
	}

	client := ssh.NewClient(c, chans, reqs)
	return &sshSession{client: client, hostKey: hostKey}, hostKey, nil
}

type sshSession struct {
	client  *ssh.Client
	hostKey string
}

func (s *sshSession) HostKey() string {
	return s.hostKey
}

func (s *sshSession) Run(ctx context.Context, cmd string) (string, error) {
	return s.exec(ctx, cmd, true, nil)
}

func (s *sshSession) RunWithInput(ctx context.Context, cmd string, input []byte) (string, error) {
	return s.exec(ctx, cmd, true, input)
}

// Output runs cmd and returns only what it wrote to stdout. stderr is
// captured separately and folded into the error, so a command that writes a
// warning there and still exits 0 cannot corrupt the value read back. See
// Session.Output's doc comment for the case that made this necessary.
func (s *sshSession) Output(ctx context.Context, cmd string) (string, error) {
	return s.exec(ctx, cmd, false, nil)
}

func (s *sshSession) exec(ctx context.Context, cmd string, merge bool, input []byte) (string, error) {
	sess, err := s.client.NewSession()
	if err != nil {
		return "", err
	}
	defer func() { _ = sess.Close() }()

	type result struct {
		out []byte
		err error
	}

	// Stdin is left nil unless there is input: an ssh.Session with a
	// non-nil Stdin copies it and then closes the remote's stdin, which is
	// what lets `cat > file` on the other side see EOF and finish.
	if input != nil {
		sess.Stdin = bytes.NewReader(input)
	}

	var stderr bytes.Buffer
	if !merge {
		sess.Stderr = &stderr
	}

	done := make(chan result, 1)
	go func() {
		if merge {
			out, err := sess.CombinedOutput(cmd)
			done <- result{out: out, err: err}
			return
		}
		// ssh.Session.Output sets Stdout itself and leaves Stderr alone,
		// which is why it was set above -- left nil it would be discarded
		// and an exit-non-zero failure would say nothing about why.
		out, err := sess.Output(cmd)
		done <- result{out: out, err: err}
	}()

	select {
	case <-ctx.Done():
		_ = sess.Close()
		return "", ctx.Err()
	case r := <-done:
		if r.err != nil && !merge && stderr.Len() > 0 {
			return "", fmt.Errorf("%w: %s", r.err, strings.TrimSpace(stderr.String()))
		}
		return string(r.out), r.err
	}
}

func (s *sshSession) ReadFile(ctx context.Context, path string) ([]byte, error) {
	out, err := s.Run(ctx, "cat "+path)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

func (s *sshSession) Close() error {
	return s.client.Close()
}

var _ io.Closer = (*sshSession)(nil)

// WaitForOurSystem blocks until the machine at addr is reachable over SSH,
// accepts our key, and carries this installation's UID in its marker file.
//
// The marker is what makes this a proof rather than a coincidence. "Something
// answers SSH at 192.0.2.210" is satisfied by any machine already at that
// address -- including the one we believed we were overwriting and in fact
// never touched.
//
// What the UID actually is, stated exactly rather than flatteringly: 16
// bytes from crypto/rand, generated per run, held in the caller's memory.
// Two things it is not:
//
//   - It is NOT baked into the image. It travels in the autoinstall seed, served
//     over plaintext HTTP on the management network, so anything that can
//     watch that network or guess the 32-hex path can learn it.
//   - It is NOT unreadable afterwards. On the mismatch path the error
//     below prints both the marker found and the UID expected, and the
//     controller records that error in status.message -- so a FAILED
//     install publishes its own UID to any account that can read the
//     object. The happy path writes it nowhere.
//
// Neither costs anything real: a UID is scoped to one installation and is
// meaningless once that installation has ended, which is the only moment
// either exposure happens. What both rule out is the claim this comment
// used to make -- "existed nowhere but inside that image" -- and what they
// leave intact is the reason the value is random rather than the
// HearthInstall's own metadata.uid: that one is readable BEFORE the install,
// by every viewer-tier account, which is when it would matter.
func WaitForOurSystem(ctx context.Context, c SSHClient, addr, user string, key []byte, uid string, every time.Duration) (string, error) {
	// Trimmed once, up front, and every later comparison uses this value.
	// Otherwise a uid with incidental whitespace passes this guard but can
	// never equal a correctly-trimmed marker below, refusing a good
	// installation forever instead of failing fast on a bad input.
	uid = strings.TrimSpace(uid)

	// Without this, an empty uid makes every unreadable marker look like a
	// match: a failed read leaves the compared content empty, "" == "" is
	// true, and a machine we never touched is accepted as ours -- the exact
	// failure this whole mechanism exists to prevent. So this is checked
	// before the loop even dials once.
	if uid == "" {
		return "", fmt.Errorf("waiting for %s: no install UID to check against, so no machine could be told apart from any other at that address", addr)
	}

	var last error
	for {
		select {
		case <-ctx.Done():
			// ctx.Err() is always part of the message, not just a fallback
			// used when no attempt has completed yet. Using it only as a
			// fallback meant a context that expired mid-loop reported only
			// the last dial's own error ("connection refused", say), which
			// reads identically to a collaborator that will never come up --
			// nothing said the deadline was what actually ended this.
			if last == nil {
				return "", fmt.Errorf("waiting for %s to come up as our system: %w, and no attempt had completed before it", addr, ctx.Err())
			}
			return "", fmt.Errorf("waiting for %s to come up as our system: %w (last attempt: %v)", addr, ctx.Err(), last)
		default:
		}

		// This is first contact: WaitForOurSystem has nothing to pin against
		// yet, so trust on first use. A later dial by a caller who already
		// holds the host key this call returns is what makes the pin real.
		sess, err := c.Dial(ctx, addr, user, key, "")
		if err != nil {
			last = err
		} else {
			// Canonical regardless of what this particular Session
			// implementation hands back -- the real client already trims at
			// capture, but WaitForOurSystem must not rely on that, since
			// Session is an interface and any implementation could differ.
			hostKey := strings.TrimSpace(sess.HostKey())
			b, readErr := sess.ReadFile(ctx, markerPath)
			_ = sess.Close()
			switch {
			// This branch is for the message, not for the refusal -- the UID
			// comparison below already refuses every unreadable marker too,
			// since a failed read leaves b empty and uid can never be empty
			// (guarded above), so "" != uid always holds. But "this is a
			// system we did not install" tells an operator something that
			// "carries UID %q, not %q" does not, especially when the first
			// %q would print empty, so its test asserts the message rather
			// than merely the refusal.
			case readErr != nil:
				last = fmt.Errorf("%s has no %s: this is a system we did not install", addr, markerPath)
			case strings.TrimSpace(string(b)) != uid:
				last = fmt.Errorf("%s carries install UID %q, not %q: this is a different system at that address",
					addr, strings.TrimSpace(string(b)), uid)
			default:
				return hostKey, nil
			}
		}

		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}
