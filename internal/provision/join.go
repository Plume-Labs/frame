package provision

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// k3sKubeconfigPath is where a k3s server writes the cluster's admin
// kubeconfig. Root-owned 0600 unless --write-kubeconfig-mode says otherwise,
// and this install deliberately does not say otherwise.
const k3sKubeconfigPath = "/etc/rancher/k3s/k3s.yaml"

// k3sInstallerURL is the k3s install script, fetched at install time -- an
// internet dependency, stated in the design (§7) rather than hidden.
const k3sInstallerURL = "https://get.k3s.io"

// k3sInstallerPath is where the script is downloaded before it is run:
// relative, so it lands in the SSH user's own home directory, which only
// that user can write -- not /tmp, where another account could plant a
// symlink at a predictable name first.
const k3sInstallerPath = "hearthrack-k3s-install.sh"

// k3sJoinTokenPath is where a join writes the token, root-owned 0600,
// before k3s is installed. The agent reads it through K3S_TOKEN_FILE, which
// the install script records in the service's environment file, so it has
// to stay there for the agent's lifetime.
const k3sJoinTokenPath = "/etc/rancher/k3s/hearthrack-join-token"

// writeJoinTokenCmd reads the token from stdin into k3sJoinTokenPath. umask
// 077 inside the root shell, rather than a chmod afterwards, so the file is
// never readable by anyone else, not even for the instant between the two.
const writeJoinTokenCmd = "sudo -n sh -c 'umask 077 && mkdir -p /etc/rancher/k3s && cat > " + k3sJoinTokenPath + "'"

// installK3s downloads the install script to a file and runs it, as two
// separate commands. It used to be `curl ... | sh`: without pipefail a
// failed download pipes nothing into sh, sh exits 0 on empty input, and
// the step "succeeds" with no k3s installed -- surfacing only as a Ready
// timeout, far from its cause. Two commands make a failed download a
// failed command.
func installK3s(ctx context.Context, sess Session, env, args string) error {
	if _, err := sess.Run(ctx, "curl -sfL -o "+k3sInstallerPath+" "+k3sInstallerURL); err != nil {
		return fmt.Errorf("downloading the k3s installer from %s: %w", k3sInstallerURL, err)
	}
	// The script is removed whatever it returned, and its own exit status
	// is what the command reports.
	cmd := env + " sh " + k3sInstallerPath + " " + args + "; rc=$?; rm -f " + k3sInstallerPath + "; exit $rc"
	_, err := sess.Run(ctx, cmd)
	return err
}

// Join installs k3s and either starts a cluster or joins one.
//
// Starting a cluster is the simpler of the two, which is the opposite of what
// one expects: --cluster-init needs no token, while joining needs the one
// that lives at /var/lib/rancher/k3s/server/node-token on a server node,
// which a pod does not read. That asymmetry is why a machine with no cluster
// at all is installable today and a machine joining one needs an
// administrator first.
//
// The k3s installer is fetched from https://get.k3s.io at a pinned
// INSTALL_K3S_VERSION -- an internet dependency, stated in the design (§7)
// rather than hidden -- downloaded to a file and run from it (installK3s).
//
// K3sVersion, ServerURL, JoinToken and nodeAddress are not passed through
// checkShellValue. That function exists for a different hazard: a value
// that lands in a single-quoted shell word inside an autoinstall early- or
// late-command, run as root in the installer, so it refuses quotes and
// backslashes outright because nothing downstream of it re-escapes them.
// That condition does not hold here -- this command never touches the
// autoinstall document -- and a
// generic refusal would also be looser than what these four values actually
// are: a k3s version, an https URL, a k3s token and an IP address each have a
// known shape, and a shape check (validateK3sVersion, validateServerURL,
// validateJoinToken, validateNodeAddress below) refuses a bad value by
// construction rather than by character blocklist. ClusterTarget reaches Join
// from a CRD an operator fills in, not from a literal already validated
// elsewhere in this package -- nothing else in internal/provision touches
// K3sVersion, ServerURL or JoinToken (checked: only join.go and types.go
// reference them) -- so "already trusted by the time it gets here" is never
// true and each of the four is validated in this function.
//
// Validation is the first line of defence and shellQuote (below) is the
// second: every value that goes on a command line is quoted regardless of
// having already passed its shape check, so a future change that loosens a
// pattern does not by itself reopen shell injection. The join token is the
// exception, because it never goes on a command line at all: it is written
// to the node through stdin (writeJoinTokenCmd) and read by the agent from
// that file. It is still shape-checked -- a token k3s would refuse is
// better refused here than as an agent that never registers.
func Join(ctx context.Context, sess Session, t ClusterTarget, nodeAddress string) ([]byte, error) {
	if err := validateK3sVersion(t.K3sVersion); err != nil {
		return nil, fmt.Errorf("cluster: %w; an unpinned or malformed install makes two machines built a week apart different machines", err)
	}
	if err := validateNodeAddress(nodeAddress); err != nil {
		return nil, fmt.Errorf("cluster: %w", err)
	}

	switch t.Mode {
	case ClusterInit:
		if err := installK3s(ctx, sess,
			"INSTALL_K3S_VERSION="+shellQuote(t.K3sVersion),
			// local-storage off: application data goes on Ceph, never on
			// the system disk beside etcd (deploy/ceph/no-local-path.yaml).
			"server --cluster-init --disable local-storage --node-ip "+shellQuote(nodeAddress)); err != nil {
			return nil, fmt.Errorf("k3s server --cluster-init: %w", err)
		}
		// sudo, not Session.ReadFile. ReadFile is `cat` as NodeUser,
		// and k3s writes this file root-owned 0600 -- this install sets no
		// --write-kubeconfig-mode, so a bare cat cannot read it. Every
		// cluster-init install failed here, which is every `hearthrack
		// bootstrap` run, the one path the whole package boundary exists
		// for.
		//
		// Fixed with sudo rather than by loosening the file's mode on the
		// machine: --write-kubeconfig-mode 0644 would leave the cluster's
		// admin credential readable by anything that ever gets a shell on
		// that node, permanently, to serve one read that happens once. The
		// autoinstall late-commands already grant NodeUser NOPASSWD:ALL
		// (autoinstall.go).
		//
		// -n so a machine where that sudoers drop-in did not land fails
		// immediately with sudo's own message instead of blocking on a
		// password prompt until this phase's deadline expires.
		// Output, not Run: Run is CombinedOutput, and `sudo` writes
		// warnings to stderr while still exiting 0 -- "sudo: unable to
		// resolve host <name>" being the one a freshly installed machine
		// produces. Merged, that text prepends to the YAML, and what
		// happens next depends on how many colons the message has:
		// two and the parse fails, one and it parses cleanly as an extra
		// top-level key that clientcmd then accepts without a word.
		// Measured both ways -- see Session.Output's comment. Output keeps
		// stderr out of the value and puts it in the error instead.
		raw, err := sess.Output(ctx, "sudo -n cat "+k3sKubeconfigPath)
		if err != nil {
			return nil, fmt.Errorf("the cluster started but its kubeconfig is not readable, so nobody can talk to it: %w", err)
		}
		// Second belt, because Session is an interface and an
		// implementation that merges anyway would put us back where we
		// started. "Silently" is literal: measured, "sudo: a password is
		// required" in front of a kubeconfig parses as valid YAML and
		// clientcmd accepts the result, so there is no error anywhere for
		// this to be a belt against -- only a Secret holding a file with
		// sudo's complaint in it. A `sudo:` line at the front is refused by
		// name instead.
		if msg, found := sudoPreamble(raw); found {
			return nil, fmt.Errorf(
				"the kubeconfig read came back with sudo's own output in front of it (%q), so it is not the file: fix that warning on the machine -- most often an /etc/hosts entry for its own hostname -- rather than parsing around it", msg)
		}
		return RewriteKubeconfigServer([]byte(raw), nodeAddress)

	case ClusterJoin:
		if err := validateJoinToken(t.JoinToken); err != nil {
			return nil, fmt.Errorf("cluster join: %w. It lives at /var/lib/rancher/k3s/server/node-token on a server node and must be placed in a Secret first", err)
		}
		if err := validateServerURL(t.ServerURL); err != nil {
			return nil, fmt.Errorf("cluster join: %w", err)
		}
		// The token travels on stdin, never on a command line: a command
		// line is in the node's process table while it runs and in every
		// log of the commands this session sent.
		if _, err := sess.RunWithInput(ctx, writeJoinTokenCmd, []byte(t.JoinToken)); err != nil {
			return nil, fmt.Errorf("writing the join token to %s on the node: %w", k3sJoinTokenPath, err)
		}
		if err := installK3s(ctx, sess,
			"INSTALL_K3S_VERSION="+shellQuote(t.K3sVersion)+
				" K3S_URL="+shellQuote(t.ServerURL)+
				" K3S_TOKEN_FILE="+shellQuote(k3sJoinTokenPath),
			"agent --node-ip "+shellQuote(nodeAddress)); err != nil {
			return nil, fmt.Errorf("k3s agent: %w", err)
		}
		return nil, nil

	default:
		return nil, fmt.Errorf("cluster: unknown mode %q", t.Mode)
	}
}

// ValidateClusterTarget runs every shape check Join makes on t, without a
// machine. It is exported for the one caller that must refuse a bad target
// even earlier than Install's own Pending phase does: `hearthrack bootstrap`,
// which reads its target from a hand-written file and should say so while
// the operator is still at the keyboard, before a BMC is ever dialled.
// Install runs it too (validatePendingSpec), so the controller path and the
// bootstrap path refuse exactly the same targets.
//
// None of its errors carry the join token: validateJoinToken reports only
// its length and character class, and validateServerURL redacts any
// password embedded in the URL it names.
func ValidateClusterTarget(t ClusterTarget) error {
	if err := validateK3sVersion(t.K3sVersion); err != nil {
		return fmt.Errorf("cluster target: %w", err)
	}
	switch t.Mode {
	case ClusterInit:
		return nil
	case ClusterJoin:
		if err := validateJoinToken(t.JoinToken); err != nil {
			return fmt.Errorf("cluster target: %w", err)
		}
		if err := validateServerURL(t.ServerURL); err != nil {
			return fmt.Errorf("cluster target: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("cluster target: unknown mode %q (want %q or %q)", t.Mode, ClusterInit, ClusterJoin)
	}
}

// sudoPreamble reports whether the first non-empty line of out is one of
// sudo's own messages, and returns it. sudo prefixes everything it says
// with "sudo: ", which is what makes this exact rather than a guess about
// what a kubeconfig cannot start with.
func sudoPreamble(out string) (string, bool) {
	for line := range strings.SplitSeq(out, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "sudo:") {
			return t, true
		}
		return "", false
	}
	return "", false
}

// k3sVersionPattern is what INSTALL_K3S_VERSION actually looks like:
// "v1.33.4+k3s1". The anchors matter as much as the body -- without them,
// "v1.33.4+k3s1; rm -rf /" would match as a prefix of something the pattern
// only partially describes.
var k3sVersionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+\+k3s[0-9]+$`)

// validateK3sVersion refuses anything that is not exactly a k3s version
// string. This is a shape check, not a character blocklist: "1.33.4" is
// shell-safe on its own -- it would pass any guard that only looks for
// metacharacters -- but it is not a k3s version, and
// INSTALL_K3S_VERSION=1.33.4 fetches a release that does not exist.
func validateK3sVersion(v string) error {
	if !k3sVersionPattern.MatchString(v) {
		return fmt.Errorf("k3s version %q does not look like a k3s version (want vX.Y.Z+k3sN)", v)
	}
	return nil
}

// joinTokenPattern is a k3s token's actual character set. A k3s token is
// shaped like K10<sha256 hex>::server:<password> -- letters, digits, colons,
// dots, underscores and hyphens. Nothing else belongs in one.
var joinTokenPattern = regexp.MustCompile(`^[A-Za-z0-9:._-]+$`)

// maxJoinTokenLen bounds the token independently of the character check: a
// well-formed-looking value of unbounded length is still not a token k3s
// issued.
const maxJoinTokenLen = 512

// validateJoinToken refuses anything outside a k3s token's character set or
// length, regardless of whether shellQuote would also escape it correctly.
//
// There is no separate v == "" check: joinTokenPattern requires one or more
// characters, so an empty token already fails the pattern below. A dedicated
// empty check would be dead code behind a passing test -- the test for it
// stays, but it passes because the pattern refuses "", not because of a
// branch that never runs.
func validateJoinToken(v string) error {
	if len(v) > maxJoinTokenLen {
		return fmt.Errorf("join token: must be between 1 and %d characters, got %d", maxJoinTokenLen, len(v))
	}
	if !joinTokenPattern.MatchString(v) {
		return fmt.Errorf("join token: contains a character outside [A-Za-z0-9:._-]")
	}
	return nil
}

// validateServerURL refuses anything that is not exactly a k3s server
// address: https, a host, and nothing else -- no path, query, fragment or
// embedded credentials. A k3s K3S_URL is "https://host:6443". Credentials in
// it are wrong on their own terms regardless of injection concerns, and this
// value travels into a shell command line and into anything that logs it, so
// user:pass@ is refused rather than silently carried along.
func validateServerURL(v string) error {
	u, err := url.Parse(v)
	if err != nil {
		// Neither v nor err is repeated here: url.Parse's error quotes the
		// input whole, and an input that fails to parse may still carry a
		// user:pass@ that the Redacted() below never got the chance to hide.
		return errors.New("server URL does not parse as a URL")
	}
	// Named by u.Redacted(), never v: a URL carrying user:pass@ is exactly
	// the one whose refusal would otherwise print the password it is being
	// refused for, whichever check below happens to refuse it first.
	name := u.Redacted()
	if u.Scheme != schemeHTTPS {
		return fmt.Errorf("server URL %q: scheme must be https, got %q", name, u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("server URL %q: no host", name)
	}
	if u.User != nil {
		return fmt.Errorf("server URL %q: must not carry embedded credentials", name)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("server URL %q: must be scheme and host only, no path, query or fragment", name)
	}
	return nil
}

// validateNodeAddress refuses anything that is not an IP address literal.
// nodeAddress becomes --node-ip on the command line and the rewritten
// kubeconfig server address; only an IP belongs in either, never a hostname
// that could resolve to something else by the time it is used.
func validateNodeAddress(v string) error {
	if net.ParseIP(v) == nil {
		return fmt.Errorf("node address %q is not an IP address", v)
	}
	return nil
}

// RewriteKubeconfigServer replaces the server address in a k3s kubeconfig.
//
// It unmarshals into map[string]any and walks clusters[].cluster.server
// rather than round-tripping through a typed struct. A typed struct only
// knows the fields someone bothered to declare on it; anything else --
// certificate-authority-data among it -- is silently dropped on the way back
// out, and a kubeconfig with no CA data is a kubeconfig nobody can use to
// talk to the cluster it names.
func RewriteKubeconfigServer(in []byte, address string) ([]byte, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(in, &doc); err != nil {
		return nil, fmt.Errorf("parsing kubeconfig: %w", err)
	}

	clustersRaw, ok := doc["clusters"]
	if !ok {
		return nil, fmt.Errorf("kubeconfig has no clusters field")
	}
	clusters, ok := clustersRaw.([]any)
	if !ok {
		return nil, fmt.Errorf("kubeconfig clusters field is not a list")
	}
	if len(clusters) == 0 {
		return nil, fmt.Errorf("kubeconfig has no clusters")
	}

	// net.JoinHostPort, not fmt.Sprintf: an IPv6 literal needs brackets in a
	// URL authority ("[::1]:6443"), and Sprintf("https://%s:6443", "::1")
	// produces "https://::1:6443", which is not a valid URL at all.
	newServer := "https://" + net.JoinHostPort(address, "6443")
	rewritten := 0
	for _, c := range clusters {
		entry, ok := c.(map[string]any)
		if !ok {
			continue
		}
		clusterRaw, ok := entry["cluster"]
		if !ok {
			continue
		}
		cluster, ok := clusterRaw.(map[string]any)
		if !ok {
			continue
		}
		cluster["server"] = newServer
		rewritten++
	}
	if rewritten == 0 {
		return nil, fmt.Errorf("kubeconfig has no cluster.server field to rewrite")
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling kubeconfig: %w", err)
	}
	return out, nil
}

// shellQuote wraps a value in single quotes and escapes embedded ones, so it
// arrives at the remote shell as exactly one word regardless of its content.
// Single quotes are the strongest quoting POSIX shells offer: everything
// between them is literal, including backslashes, newlines and control
// characters, with the one exception being a single quote itself, which
// cannot appear inside a single-quoted string at all. That exception is
// handled by ending the quoted string, emitting a backslash-escaped literal
// quote outside it, and reopening the quoted string right after.
//
// This runs on every value Join places on a command line regardless of
// validation above: validation is what a well-behaved caller satisfies,
// quoting is what still holds if a future change loosens a pattern.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
