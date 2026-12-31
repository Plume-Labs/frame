package provision

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// errNotFound is what a Session.ReadFile returns for a path that is not
// there -- the same shape fakeSession.ReadFile uses for its own "no such
// file" case, named here because recordingSession's files map needs the same
// miss behavior and job.go's callers must be able to tell "not found" apart
// from a real transport error in the tests below.
var errNotFound = errors.New("no such file")

// recordingSession embeds fakeSession so it inherits HostKey/Close, but
// overrides Run and ReadFile to record what Join actually sends rather than
// the fixed answers fakeSession gives every caller.
type recordingSession struct {
	fakeSession
	cmds       []string
	files      map[string]string
	sudoStderr string
	// inputs records what RunWithInput fed each command on stdin, by
	// command.
	inputs map[string]string
	// failOn, when set, makes every command containing it fail -- the way
	// curl -f fails on an HTTP error or sudo on a missing drop-in.
	failOn string
}

func (r *recordingSession) RunWithInput(ctx context.Context, cmd string, input []byte) (string, error) {
	if r.inputs == nil {
		r.inputs = map[string]string{}
	}
	r.inputs[cmd] = string(input)
	return r.Run(ctx, cmd)
}

// needsRoot is the one file-permission fact about the installed machine
// that this package got wrong. k3s writes its kubeconfig root-owned 0600
// and Join sets no --write-kubeconfig-mode, so the hearthrack user cannot `cat`
// it. Everything else Hearthrack reads over SSH -- the install marker -- the
// installer chmods 444 on purpose.
//
// A fake that served every file to a bare `cat` is what let `cluster: init`
// ship unable to read the kubeconfig it had just created: every test was
// green against a machine more permissive than the real one.
func (r *recordingSession) needsRoot(path string) bool {
	return path == k3sKubeconfigPath
}

// sudoStderr, when set, is what sudo writes to STDERR while still exiting
// 0 -- "sudo: unable to resolve host <name>" is the one a freshly installed
// machine produces. Run merges it into its result, the way CombinedOutput
// does on a real session; Output does not, which is the whole point of
// having both.
func (r *recordingSession) Run(_ context.Context, cmd string) (string, error) {
	r.cmds = append(r.cmds, cmd)
	out, err := r.exec(cmd)
	if err != nil {
		return "", err
	}
	if r.sudoStderr != "" && strings.HasPrefix(cmd, "sudo ") {
		return r.sudoStderr + "\n" + out, nil
	}
	return out, nil
}

func (r *recordingSession) Output(_ context.Context, cmd string) (string, error) {
	r.cmds = append(r.cmds, cmd)
	return r.exec(cmd)
}

func (r *recordingSession) exec(cmd string) (string, error) {
	if r.failOn != "" && strings.Contains(cmd, r.failOn) {
		return "", errors.New("exit status 22")
	}
	if path, ok := strings.CutPrefix(cmd, "sudo -n cat "); ok {
		if b, ok := r.files[path]; ok {
			return b, nil
		}
		return "", errNotFound
	}
	if path, ok := strings.CutPrefix(cmd, "cat "); ok {
		b, ok := r.files[path]
		switch {
		case !ok:
			return "", errNotFound
		case r.needsRoot(path):
			return "", errors.New("cat: " + path + ": Permission denied")
		default:
			return b, nil
		}
	}
	return "", nil
}

func (r *recordingSession) ReadFile(ctx context.Context, path string) ([]byte, error) {
	out, err := r.Run(ctx, "cat "+path)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

const k3sKubeconfig = `apiVersion: v1
clusters:
- cluster:
    certificate-authority-data: QQ==
    server: https://127.0.0.1:6443
  name: default
contexts:
- context: {cluster: default, user: default}
  name: default
current-context: default
kind: Config
users:
- name: default
  user: {client-certificate-data: QQ==, client-key-data: QQ==}
`

// Creating a cluster needs no token. That is the fact that makes the G9
// installable today, and it is the opposite of what one expects.
func TestJoinInitNeedsNoToken(t *testing.T) {
	s := &recordingSession{files: map[string]string{"/etc/rancher/k3s/k3s.yaml": k3sKubeconfig}}
	kc, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"}, "192.0.2.210")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(s.cmds, "\n")
	if !strings.Contains(joined, "--cluster-init") {
		t.Errorf("no --cluster-init in:\n%s", joined)
	}
	if !strings.Contains(joined, "--disable local-storage") {
		t.Errorf("local-path storage is left on, so data can land on the system disk:\n%s", joined)
	}
	if !strings.Contains(joined, `INSTALL_K3S_VERSION='v1.33.4+k3s1'`) {
		t.Error("the k3s version is not pinned")
	}
	if !strings.Contains(string(kc), "https://192.0.2.210:6443") {
		t.Errorf("kubeconfig still points at localhost:\n%s", kc)
	}
}

// C2. k3s writes /etc/rancher/k3s/k3s.yaml root-owned 0600 and this install
// sets no --write-kubeconfig-mode, so the read has to be privileged. The
// command is asserted, not only the outcome: a fake that happened to answer
// a bare cat would make the outcome green against the broken version.
func TestJoinInitReadsTheKubeconfigAsRoot(t *testing.T) {
	s := &recordingSession{files: map[string]string{k3sKubeconfigPath: k3sKubeconfig}}
	if _, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"}, "192.0.2.210"); err != nil {
		t.Fatal(err)
	}
	var read string
	for _, c := range s.cmds {
		if strings.Contains(c, k3sKubeconfigPath) && !strings.Contains(c, "get.k3s.io") {
			read = c
		}
	}
	if read == "" {
		t.Fatalf("no command read %s at all:\n%s", k3sKubeconfigPath, strings.Join(s.cmds, "\n"))
	}
	if !strings.HasPrefix(read, "sudo ") {
		t.Errorf("the kubeconfig is read with %q; k3s writes it root-owned 0600, so an unprivileged read fails every cluster-init install in Joining", read)
	}
}

// A cluster that exists and nobody can talk to is not a delivered cluster.
//
// The error message is asserted, not just its presence: with an empty files
// map, disabling the "if err != nil" guard around sess.ReadFile still leaves
// this test green if only err==nil is checked. RewriteKubeconfigServer is
// then handed nil bytes; yaml.Unmarshal succeeds into a nil map; its own "no
// clusters field" guard fires and returns an error instead, for the wrong
// reason. Checking for the ReadFile guard's specific wording ("kubeconfig is
// not readable") is what makes only that guard able to satisfy this test.
func TestJoinInitFailsLoudlyIfTheKubeconfigNeverAppears(t *testing.T) {
	s := &recordingSession{files: map[string]string{}}
	_, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"}, "192.0.2.210")
	if err == nil {
		t.Fatal("want an error when k3s.yaml is not there, got nil")
	}
	if !strings.Contains(err.Error(), "kubeconfig is not readable") {
		t.Errorf("error = %q; it must name the unreadable kubeconfig, not a downstream guard that never should have run", err)
	}
}

func TestJoinRequiresATokenAndAServerURL(t *testing.T) {
	for name, target := range map[string]ClusterTarget{
		"no token":  {Mode: ClusterJoin, ServerURL: "https://192.0.2.201:6443", K3sVersion: "v1.33.4+k3s1"},
		"no server": {Mode: ClusterJoin, JoinToken: "K10x", K3sVersion: "v1.33.4+k3s1"},
	} {
		s := &recordingSession{files: map[string]string{}}
		if _, err := Join(context.Background(), s, target, "192.0.2.210"); err == nil {
			t.Errorf("%s: want an error, got nil", name)
		}
	}
}

// The kubeconfig fixture is supplied so nothing downstream of
// validateK3sVersion could produce the error instead: with an empty files
// map, Join would still fail -- at the ReadFile step -- even with the
// version guard disabled entirely, and the test would prove nothing about
// that guard specifically.
func TestJoinRefusesAnUnpinnedK3sVersion(t *testing.T) {
	s := &recordingSession{files: map[string]string{"/etc/rancher/k3s/k3s.yaml": k3sKubeconfig}}
	if _, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit}, "192.0.2.210"); err == nil {
		t.Fatal("want an error for an empty k3s version, got nil")
	}
}

func TestRewriteKubeconfigServerReplacesOnlyTheServer(t *testing.T) {
	out, err := RewriteKubeconfigServer([]byte(k3sKubeconfig), "192.0.2.210")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "127.0.0.1") {
		t.Error("localhost survived the rewrite")
	}
	if !strings.Contains(string(out), "certificate-authority-data") {
		t.Error("the rewrite dropped the CA data")
	}
}

// An IPv6 node address must come out bracketed in the rewritten server URL
// ("[::1]:6443", not "::1:6443", which is not even a valid URL authority).
func TestRewriteKubeconfigServerBracketsAnIPv6Address(t *testing.T) {
	out, err := RewriteKubeconfigServer([]byte(k3sKubeconfig), "::1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "https://[::1]:6443") {
		t.Errorf("IPv6 address was not bracketed:\n%s", out)
	}
}

// A kubeconfig whose clusters list has entries, but none shaped like
// clusters[].cluster.server, must fail loudly rather than return the
// original document unchanged and unrewritten: silently succeeding here is
// the same "cluster nobody can talk to" failure decision 6 exists to catch,
// just triggered by a malformed document instead of a missing one.
func TestRewriteKubeconfigServerFailsIfNoClusterEntryHasTheExpectedShape(t *testing.T) {
	const malformed = `clusters:
- name: default
`
	if _, err := RewriteKubeconfigServer([]byte(malformed), "192.0.2.210"); err == nil {
		t.Fatal("a kubeconfig with no cluster.server field to rewrite was accepted")
	}
}

// A token carrying shell metacharacters never reaches the command line at
// all: validateJoinToken's character allowlist refuses it before Join builds
// or sends anything. shellQuote is a second line of defence for values that
// pass validation, not the only one -- it is proven independently, on its
// own, in TestShellQuoteEscapesEmbeddedSingleQuotes below, because an
// untested second line is not a line of defence.
func TestJoinRefusesAJoinTokenThatWouldNeedShellEscaping(t *testing.T) {
	s := &recordingSession{files: map[string]string{}}
	target := ClusterTarget{
		Mode:       ClusterJoin,
		ServerURL:  "https://192.0.2.201:6443",
		JoinToken:  "K10x'; rm -rf / #",
		K3sVersion: "v1.33.4+k3s1",
	}
	if _, err := Join(context.Background(), s, target, "192.0.2.210"); err == nil {
		t.Fatal("a join token containing shell metacharacters was accepted")
	}
	if len(s.cmds) != 0 {
		t.Errorf("Join ran a command before validating the token: %v", s.cmds)
	}
}

// shellQuote is tested directly, independent of the validators above, because
// it is the second line of defence and an untested second line is not one.
func TestShellQuoteEscapesEmbeddedSingleQuotes(t *testing.T) {
	got := shellQuote(`it's a token`)
	want := `'it'\''s a token'`
	if got != want {
		t.Errorf("shellQuote(%q) = %q, want %q", `it's a token`, got, want)
	}
}

// --- validateK3sVersion ---
//
// "1.33.4" (no v, no +k3sN) is shell-safe on its own -- it would pass any
// guard that only looks for metacharacters -- so refusing it is what proves
// this is a shape check, not a character blocklist wearing a version-shaped
// name.
func TestValidateK3sVersionRefusesAMissingVPrefix(t *testing.T) {
	if err := validateK3sVersion("1.33.4+k3s1"); err == nil {
		t.Fatal("a version missing its v prefix was accepted")
	}
}

func TestValidateK3sVersionRefusesAMissingK3sSuffix(t *testing.T) {
	if err := validateK3sVersion("v1.33.4"); err == nil {
		t.Fatal("a version missing its +k3sN suffix was accepted")
	}
}

func TestValidateK3sVersionAcceptsAWellFormedVersion(t *testing.T) {
	if err := validateK3sVersion("v1.33.4+k3s1"); err != nil {
		t.Errorf("a well-formed version was refused: %v", err)
	}
}

// --- validateJoinToken ---
//
// "K10xTOKEN/extra" contains a "/", which is not a shell metacharacter --
// nothing about it needs shellQuote's escaping -- so refusing it is what
// proves the check is a character-set allowlist tied to what a k3s token
// actually looks like, not injection defence wearing a token-shaped name.
func TestValidateJoinTokenRefusesACharacterOutsideTheSet(t *testing.T) {
	if err := validateJoinToken("K10xTOKEN/extra"); err == nil {
		t.Fatal("a token containing a character outside [A-Za-z0-9:._-] was accepted")
	}
}

func TestValidateJoinTokenRefusesAnEmptyToken(t *testing.T) {
	if err := validateJoinToken(""); err == nil {
		t.Fatal("an empty token was accepted")
	}
}

func TestValidateJoinTokenRefusesATokenLongerThanTheBound(t *testing.T) {
	if err := validateJoinToken(strings.Repeat("a", maxJoinTokenLen+1)); err == nil {
		t.Fatal("a token past the length bound was accepted")
	}
}

func TestValidateJoinTokenAcceptsAWellFormedToken(t *testing.T) {
	if err := validateJoinToken("K10abcdef123::server:mypassword"); err != nil {
		t.Errorf("a well-formed token was refused: %v", err)
	}
}

// --- validateServerURL ---
//
// "https://192.0.2.201:6443/extra" is shell-safe -- a path segment is not
// a metacharacter -- so refusing it is what proves the check enforces "k3s
// server URL", not merely "parses as a URL".
func TestValidateServerURLRefusesAPath(t *testing.T) {
	if err := validateServerURL("https://192.0.2.201:6443/extra"); err == nil {
		t.Fatal("a server URL with a path was accepted")
	}
}

func TestValidateServerURLRefusesNonHTTPS(t *testing.T) {
	if err := validateServerURL("http://192.0.2.201:6443"); err == nil {
		t.Fatal("a non-https server URL was accepted")
	}
}

// "https://" (no host, and also no path/query/fragment) is what isolates
// this guard: "https:///path" also has an empty host, but the path check
// below would refuse it too, so disabling the host check alone would not
// turn that test red -- it would prove nothing about this branch specifically.
func TestValidateServerURLRefusesNoHost(t *testing.T) {
	if err := validateServerURL("https://"); err == nil {
		t.Fatal("a server URL with no host was accepted")
	}
}

// "https://user:pass@192.0.2.201:6443" satisfies every other check here --
// https scheme, non-empty host, no path/query/fragment -- so refusing it is
// what isolates this guard specifically: disabling it alone, and nothing
// else, is what would need to turn this test red.
func TestValidateServerURLRefusesEmbeddedCredentials(t *testing.T) {
	if err := validateServerURL("https://user:pass@192.0.2.201:6443"); err == nil {
		t.Fatal("a server URL with embedded credentials was accepted")
	}
}

func TestValidateServerURLAcceptsSchemeAndHostOnly(t *testing.T) {
	if err := validateServerURL("https://192.0.2.201:6443"); err != nil {
		t.Errorf("a scheme-and-host-only server URL was refused: %v", err)
	}
}

// --- validateNodeAddress ---
//
// "node1.example.internal" is shell-safe -- it is what a hostname reaching
// this point would actually look like -- so refusing it is what proves the
// check requires an IP literal, not merely "looks like an address".
func TestValidateNodeAddressRefusesAHostname(t *testing.T) {
	if err := validateNodeAddress("node1.example.internal"); err == nil {
		t.Fatal("a hostname was accepted as a node address")
	}
}

func TestValidateNodeAddressAcceptsAnIP(t *testing.T) {
	if err := validateNodeAddress("192.0.2.210"); err != nil {
		t.Errorf("a valid IP was refused: %v", err)
	}
}

// --- wiring: Join actually calls the validators above, not just the
// empty-string checks the earlier tests in this file cover ---

// Same masking risk as TestJoinRefusesAnUnpinnedK3sVersion above, and it
// bit this exact test in review: with an empty files map, disabling
// validateK3sVersion entirely still left this test green, because Join fails
// at the ReadFile step regardless. The kubeconfig fixture below closes that
// -- with it present, a defeated version guard makes Join succeed all the
// way through, so only the guard being intact turns this red for the right
// reason.
func TestJoinRefusesAMalformedK3sVersion(t *testing.T) {
	s := &recordingSession{files: map[string]string{"/etc/rancher/k3s/k3s.yaml": k3sKubeconfig}}
	if _, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit, K3sVersion: "1.33.4"}, "192.0.2.210"); err == nil {
		t.Fatal("a malformed but non-empty k3s version was accepted")
	}
}

// Not a masking-risk test -- there is no third fixture state to get wrong
// here. K3sVersion and nodeAddress are valid, so neither of the two guards
// ahead of the switch can fire, and an unrecognized Mode matches neither
// ClusterInit nor ClusterJoin, so the default branch is the only path left
// that returns anything at all.
func TestJoinRefusesAnUnknownMode(t *testing.T) {
	s := &recordingSession{files: map[string]string{}}
	if _, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterMode("bogus"), K3sVersion: "v1.33.4+k3s1"}, "192.0.2.210"); err == nil {
		t.Fatal("an unrecognized cluster mode was accepted")
	}
}

func TestJoinRefusesAServerURLWithAPath(t *testing.T) {
	s := &recordingSession{files: map[string]string{}}
	target := ClusterTarget{Mode: ClusterJoin, ServerURL: "https://192.0.2.201:6443/extra", JoinToken: "K10abcdef123::server:mypassword", K3sVersion: "v1.33.4+k3s1"}
	if _, err := Join(context.Background(), s, target, "192.0.2.210"); err == nil {
		t.Fatal("a server URL with a path was accepted")
	}
}

// The kubeconfig fixture is supplied here, unlike the other Join-level
// wiring tests: with no fixture, Join would fail at the ReadFile step
// regardless of whether the node address guard ran, and the test would prove
// nothing about that guard specifically. With the fixture present, a defeated
// guard makes Join succeed -- proceeding all the way to
// RewriteKubeconfigServer with an address that was never checked -- so only
// the guard being intact turns this red for the right reason.
func TestJoinRefusesANodeAddressThatIsNotAnIP(t *testing.T) {
	s := &recordingSession{files: map[string]string{"/etc/rancher/k3s/k3s.yaml": k3sKubeconfig}}
	if _, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"}, "not-an-ip"); err == nil {
		t.Fatal("a non-IP node address was accepted")
	}
}

// Session.Run is CombinedOutput, and `sudo` writes to stderr while still
// exiting 0 -- "sudo: unable to resolve host <name>" on a freshly installed
// machine is the common one. Merged, that text prepends to the YAML,
// "sudo: X: Y" is not parseable, and the cluster's only admin credential is
// lost behind an error about indentation.
func TestJoinInitSurvivesASudoWarningOnStderr(t *testing.T) {
	// Both measured shapes. The two-colon one makes yaml.Unmarshal fail;
	// the one-colon one parses CLEANLY as an extra top-level key that
	// clientcmd accepts without error -- so that case has no failure for
	// anything downstream to notice, only a Secret holding a file with
	// sudo's complaint in it.
	for _, warn := range []string{
		"sudo: unable to resolve host node-zero: Name or service not known",
		"sudo: a password is required",
	} {
		s := &recordingSession{
			files:      map[string]string{k3sKubeconfigPath: k3sKubeconfig},
			sudoStderr: warn,
		}
		kc, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"}, "192.0.2.210")
		if err != nil {
			t.Fatalf("%q on stderr lost the kubeconfig: %v", warn, err)
		}
		if !strings.Contains(string(kc), "https://192.0.2.210:6443") {
			t.Errorf("%q: kubeconfig is not the rewritten one:\n%s", warn, kc)
		}
		if strings.Contains(string(kc), "sudo:") {
			t.Errorf("%q: sudo's own output is inside the kubeconfig:\n%s", warn, kc)
		}
	}
}

// The positive control for the test above: the fake really does merge on
// Run. Without this, a fake whose sudoStderr did nothing at all would make
// that test pass against a Join that still used Run.
func TestRecordingSessionRunMergesStderrAndOutputDoesNot(t *testing.T) {
	s := &recordingSession{
		files:      map[string]string{k3sKubeconfigPath: k3sKubeconfig},
		sudoStderr: "sudo: unable to resolve host node-zero",
	}
	merged, err := s.Run(context.Background(), "sudo -n cat "+k3sKubeconfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(merged, "sudo:") {
		t.Fatalf("Run did not merge stderr, so the test above proves nothing:\n%s", merged)
	}
	clean, err := s.Output(context.Background(), "sudo -n cat "+k3sKubeconfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(clean, "sudo:") {
		t.Errorf("Output merged stderr:\n%s", clean)
	}
}

// Session is an interface, so an implementation that merges anyway would
// put this back where it started -- silently, as a YAML syntax error. The
// second belt refuses a sudo preamble by name instead of parsing around it.
func TestJoinInitRefusesAKubeconfigWithSudoOutputInFrontOfIt(t *testing.T) {
	s := &mergingSession{recordingSession: recordingSession{
		files: map[string]string{k3sKubeconfigPath: k3sKubeconfig},
	}}
	_, err := Join(context.Background(), s, ClusterTarget{Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"}, "192.0.2.210")
	if err == nil {
		t.Fatal("a kubeconfig with sudo's output in front of it was accepted")
	}
	if !strings.Contains(err.Error(), "sudo") {
		t.Errorf("error = %q; it must name sudo, not report a YAML syntax error the operator cannot act on", err)
	}
}

// mergingSession is a Session that ignores the stdout/stderr split -- the
// implementation the guard above exists for.
type mergingSession struct {
	recordingSession
}

func (m *mergingSession) Output(ctx context.Context, cmd string) (string, error) {
	out, err := m.recordingSession.Output(ctx, cmd)
	if err != nil || !strings.HasPrefix(cmd, "sudo ") {
		return out, err
	}
	return "sudo: unable to resolve host node-zero\n" + out, nil
}

func TestSudoPreambleOnlyLooksAtTheFirstNonEmptyLine(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want bool
	}{
		"sudo warning first":         {"sudo: unable to resolve host x\napiVersion: v1\n", true},
		"blank lines then sudo":      {"\n\nsudo: whatever\n", true},
		"a real kubeconfig":          {k3sKubeconfig, false},
		"empty":                      {"", false},
		"the word sudo further down": {"apiVersion: v1\n# installed with sudo: yes\n", false},
	} {
		if _, got := sudoPreamble(tc.in); got != tc.want {
			t.Errorf("%s: sudoPreamble = %v, want %v", name, got, tc.want)
		}
	}
}

// --- ValidateClusterTarget ---
//
// The one entry point `hearthrack bootstrap` calls at load time, so a join
// config missing its token or its server is refused while the operator is
// still at the keyboard. Each case below differs from goodJoinTarget() in
// exactly one field, so each one isolates one refusal.
func goodJoinTarget() ClusterTarget {
	return ClusterTarget{
		Mode:       ClusterJoin,
		ServerURL:  "https://192.0.2.201:6443",
		JoinToken:  "K10abcdef123::server:mypassword",
		K3sVersion: "v1.33.4+k3s1",
	}
}

func TestValidateClusterTargetRefusesAnIncompleteJoin(t *testing.T) {
	for name, mutate := range map[string]func(*ClusterTarget){
		"no join token":         func(c *ClusterTarget) { c.JoinToken = "" },
		"no server URL":         func(c *ClusterTarget) { c.ServerURL = "" },
		"an http server URL":    func(c *ClusterTarget) { c.ServerURL = "http://192.0.2.201:6443" },
		"no k3s version":        func(c *ClusterTarget) { c.K3sVersion = "" },
		"an unknown mode":       func(c *ClusterTarget) { c.Mode = "rejoin" },
		"a malformed token":     func(c *ClusterTarget) { c.JoinToken = "K10 abc" },
		"a server URL with a /": func(c *ClusterTarget) { c.ServerURL = "https://192.0.2.201:6443/" },
	} {
		target := goodJoinTarget()
		mutate(&target)
		if err := ValidateClusterTarget(target); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The positive controls: without them, a ValidateClusterTarget that refused
// everything would pass the test above for the wrong reason.
func TestValidateClusterTargetAcceptsACompleteJoinAndAnInit(t *testing.T) {
	if err := ValidateClusterTarget(goodJoinTarget()); err != nil {
		t.Errorf("a complete join target was refused: %v", err)
	}
	if err := ValidateClusterTarget(ClusterTarget{Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"}); err != nil {
		t.Errorf("an init target with no token or server was refused: %v", err)
	}
}

// A refusal must not become the leak. The token is refused for its
// characters, and the URL for its embedded credentials and, separately, for
// its scheme -- the scheme case is the one that used to print v whole,
// password included, because it ran before the credentials check.
func TestValidateClusterTargetNeverPrintsASecret(t *testing.T) {
	const secret = "s3cr3tpassw0rd"
	for name, mutate := range map[string]func(*ClusterTarget){
		"a token with a space":             func(c *ClusterTarget) { c.JoinToken = "K10::server:" + secret + " x" },
		"credentials in an https URL":      func(c *ClusterTarget) { c.ServerURL = "https://admin:" + secret + "@192.0.2.201:6443" },
		"credentials in an http URL":       func(c *ClusterTarget) { c.ServerURL = "http://admin:" + secret + "@192.0.2.201:6443" },
		"credentials in an unparsable URL": func(c *ClusterTarget) { c.ServerURL = "https://admin:" + secret + "@[::1" },
	} {
		target := goodJoinTarget()
		mutate(&target)
		err := ValidateClusterTarget(target)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error carries the secret: %v", name, err)
		}
	}
}

// --- the installer is downloaded, then run; the token travels on stdin ---

func goodTargets() map[string]ClusterTarget {
	return map[string]ClusterTarget{
		"init": {Mode: ClusterInit, K3sVersion: "v1.33.4+k3s1"},
		"join": goodJoinTarget(),
	}
}

// installerRunForm is the start of the command that runs the downloaded
// installer: its INSTALL_K3S_VERSION (and, on a join, K3S_URL and
// K3S_TOKEN_FILE), then sh on the file.
var installerRunForm = regexp.MustCompile(
	`^INSTALL_K3S_VERSION='[^']*'( K3S_URL='[^']*' K3S_TOKEN_FILE='[^']*')? sh ` + regexp.QuoteMeta(k3sInstallerPath) + ` `)

// `curl ... | sh` had no pipefail: a failed download fed sh nothing, sh
// exited 0, and Join reported success with no k3s on the machine. The
// download is now its own command, before the one that runs the script.
func TestJoinDownloadsTheInstallerBeforeRunningIt(t *testing.T) {
	for mode, target := range goodTargets() {
		s := &recordingSession{files: map[string]string{k3sKubeconfigPath: k3sKubeconfig}}
		if _, err := Join(context.Background(), s, target, "192.0.2.210"); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		download, run := -1, -1
		for i, c := range s.cmds {
			if c == "curl -sfL -o "+k3sInstallerPath+" "+k3sInstallerURL {
				download = i
				continue
			}
			if !strings.Contains(c, k3sInstallerPath) {
				continue
			}
			// Any other command naming the script is the run: it must be
			// the environment, then sh on the downloaded file -- nothing in
			// front of it, and no pipe anywhere in it. Matching "| sh" let
			// `curl ... | VAR=... sh` through.
			if !installerRunForm.MatchString(c) || strings.Contains(c, "|") {
				t.Errorf("%s: the installer is not run from its downloaded file alone: %s", mode, c)
			}
			run = i
		}
		if download < 0 || run < 0 || download > run {
			t.Errorf("%s: want a download then a run of %s, got:\n%s", mode, k3sInstallerPath, strings.Join(s.cmds, "\n"))
		}
	}
}

func TestJoinFailsWhenTheInstallerDownloadFails(t *testing.T) {
	for mode, target := range goodTargets() {
		s := &recordingSession{files: map[string]string{k3sKubeconfigPath: k3sKubeconfig}, failOn: "curl -sfL -o"}
		_, err := Join(context.Background(), s, target, "192.0.2.210")
		if err == nil {
			t.Errorf("%s: a failed installer download was reported as success", mode)
			continue
		}
		if !strings.Contains(err.Error(), "downloading the k3s installer") {
			t.Errorf("%s: the error does not name the download: %v", mode, err)
		}
		for _, c := range s.cmds {
			if strings.Contains(c, " sh "+k3sInstallerPath) {
				t.Errorf("%s: the installer was run after its download failed: %s", mode, c)
			}
		}
	}
}

// The token is on no command line -- not the one that writes it, not the
// one that installs the agent -- and reaches the node on stdin, before the
// agent that reads it is installed.
func TestJoinNeverPutsTheTokenOnACommandLine(t *testing.T) {
	target := goodJoinTarget()
	s := &recordingSession{files: map[string]string{}}
	if _, err := Join(context.Background(), s, target, "192.0.2.210"); err != nil {
		t.Fatal(err)
	}
	for _, c := range s.cmds {
		if strings.Contains(c, target.JoinToken) || strings.Contains(c, "K3S_TOKEN=") {
			t.Errorf("the join token is on a command line: %s", c)
		}
	}
	if s.inputs[writeJoinTokenCmd] != target.JoinToken {
		t.Errorf("the token was not written through stdin: inputs = %d commands", len(s.inputs))
	}
	write, install := -1, -1
	for i, c := range s.cmds {
		if c == writeJoinTokenCmd {
			write = i
		}
		if strings.Contains(c, "K3S_TOKEN_FILE='"+k3sJoinTokenPath+"'") {
			install = i
		}
	}
	if write < 0 || install < 0 || write > install {
		t.Errorf("want the token written, then the agent installed with K3S_TOKEN_FILE; got:\n%s", strings.Join(s.cmds, "\n"))
	}
}

func TestJoinFailsWhenTheTokenCannotBeWritten(t *testing.T) {
	s := &recordingSession{files: map[string]string{}, failOn: "umask 077"}
	if _, err := Join(context.Background(), s, goodJoinTarget(), "192.0.2.210"); err == nil {
		t.Fatal("a join whose token never reached the node was reported as success")
	}
	for _, c := range s.cmds {
		if strings.Contains(c, "curl") {
			t.Errorf("k3s was installed after the token write failed: %s", c)
		}
	}
}
