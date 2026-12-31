// Package provision installs an operating system on a machine and joins it to
// a cluster. It imports nothing from Kubernetes: its two consumers are a
// controller, which runs inside a cluster, and a command, which runs when no
// cluster exists yet. The interfaces below are what those consumers implement.
package provision

import (
	"context"
	"time"
)

type Spec struct {
	UID          string // proves this system came out of this image
	Hostname     string
	Network      Network
	Layout       Layout
	SSHPublicKey string // an authorized_keys line; never a private key
	// U2FKeys are pam_u2f credentials (hack/enroll-yubikey.sh) that let the
	// NodeUser account log in on the local console with a FIDO2 key and its PIN
	// instead of a password. Each is "keyHandle,publicKey,type,options": public
	// material, written to the installed system's /etc/Yubico/u2f_keys. Empty:
	// no console login at all (the account has no password). SSH is unaffected.
	U2FKeys []string
	// Role is what the node is for: one of the Role* constants, recorded in
	// /etc/hearthrack-node-role on the installed system so the join that follows
	// (by hand, or by the controller) knows which taints and labels to apply.
	// Empty: not recorded. It changes nothing about the installation itself.
	Role string
	// Keyboard is the console keyboard layout of the installed system (one of
	// KeyboardLayouts). Empty means "us". It matters for the local login: a
	// security key's PIN is typed on this layout.
	Keyboard string
	// NodeZero makes the installed system start a new cluster on its first
	// boot and serve the console: the node-zero bundle the guided-installer
	// medium carries (hack/build-node-zero-bundle.sh, at /hearthrack/node-zero) is
	// copied to the target and its first-boot unit enabled. Control-plane
	// roles only. Set by the guided installer, never from JSON: provisiond's
	// images carry no bundle, and a second node starting its own cluster
	// would split it.
	NodeZero bool `json:"-"`
	// ConsoleName is the DNS name the new cluster's console is served under, over
	// HTTPS with a private CA. Empty: the console stays on http://localhost:8080.
	// PublishConsole also opens it on the machine's own address (port 443);
	// without it the console listens on loopback only, whatever its name.
	// NodeZero only.
	ConsoleName    string `json:"-"`
	PublishConsole bool   `json:"-"`
	Cluster        ClusterTarget
	// BootMode is "UEFI" or "Legacy". Set by Install from Options.BootMode,
	// not by callers: the image's disk layout depends on it.
	BootMode string
}

// Network, Layout, Disk and ClusterTarget carry yaml tags even though this
// package has no YAML consumer of its own (Spec travels as JSON through
// server.go's build API, which ignores them). cmd/bootstrap's Config embeds
// these types directly, and its config file is the one file in the whole
// lot a human hand-writes -- with no struct tags, the keys they would have
// to type are the lowercased, unseparated Go field names (serverurl,
// jointoken, k3sversion), discoverable only by reading this source file.
// The moment they write that file is the moment a cluster is gone and
// they are rebuilding node zero from a laptop; guessing key names then is
// the worst possible time. Chosen to match Config's own tags (config.go):
// lowerCamelCase, acronyms kept upper (byID, sizeBytes, serverURL).
type Network struct {
	// DHCP leaves the address to the network's DHCP server, for an image
	// burned to a USB key for a machine whose address is not decided yet
	// (provisiond's build API, `hack/build-iso.sh --dhcp`). Address, Gateway
	// and DNS must then be empty, and no bond or VLAN may be declared. Install
	// refuses it: the controller waits for SSH at a known address.
	DHCP    bool     `yaml:"dhcp,omitempty"`
	Address string   `yaml:"address"` // CIDR, e.g. "192.0.2.210/24"
	Gateway string   `yaml:"gateway"`
	DNS     []string `yaml:"dns"`
	// Bond aggregates ports into one LACP link (802.3ad). Nil: no bond.
	Bond *Bond `yaml:"bond,omitempty"`
	// VLAN tags the address's traffic. Nil: untagged.
	VLAN *VLAN `yaml:"vlan,omitempty"`
}

// Bond is an 802.3ad (LACP) bond over ports named by MAC address. The mode
// is not a choice: LACP is what the switch side is configured for, and a
// bond that silently fell back to another mode would pass every check here
// and halve the link on the wire.
type Bond struct {
	// Members are the ports' permanent MAC addresses, at least two.
	Members []string `yaml:"members"`
}

// VLAN carries the address on a tagged VLAN. Its parent is the bond when
// there is one, otherwise the port named by ParentMAC.
type VLAN struct {
	ID        int32  `yaml:"id"`
	ParentMAC string `yaml:"parentMAC,omitempty"`
}

type LayoutKind string

const (
	LayoutSingleDisk LayoutKind = "single-disk"
	LayoutMirror     LayoutKind = "mirror"
)

// Layout has no raw escape hatch -- see InstallLayout's comment in
// api/hearthrack/v1beta1/hearthinstall_types.go for why it was removed rather
// than kept as a way out that could not express what it existed for.
type Layout struct {
	Kind  LayoutKind `yaml:"kind"`
	Disks []Disk     `yaml:"disks"`
}

type Disk struct {
	ByID      string `yaml:"byID"`      // "/dev/disk/by-id/..."
	SizeBytes int64  `yaml:"sizeBytes"` // asserted on the machine before partitioning
}

type ClusterMode string

const (
	ClusterInit ClusterMode = "init"
	ClusterJoin ClusterMode = "join"
)

type ClusterTarget struct {
	Mode       ClusterMode `yaml:"mode"`
	ServerURL  string      `yaml:"serverURL"` // only for ClusterJoin
	JoinToken  string      `yaml:"joinToken"` // only for ClusterJoin; never enters the image
	K3sVersion string      `yaml:"k3sVersion"`
}

// Phase is where an installation stands in its lifecycle. Every transition is
// tied to a signal that can be read, not inferred from elapsed time -- except
// by a phase running out of its own budget, which is itself a read signal.
type Phase string

const (
	PhasePending       Phase = "Pending"
	PhasePreparing     Phase = "Preparing"
	PhaseMediaAttached Phase = "MediaAttached"
	PhaseInstalling    Phase = "Installing"
	PhaseInstalled     Phase = "Installed"
	PhaseJoining       Phase = "Joining"
	PhaseReady         Phase = "Ready"
	PhaseFailed        Phase = "Failed"
)

// BMC is the out-of-band interface Install drives: attaching installer
// media, setting a one-time boot override, and power-cycling the machine.
type BMC interface {
	Serial(ctx context.Context) (string, error)
	InsertMedia(ctx context.Context, url string) error
	MediaInserted(ctx context.Context) (bool, error)
	EjectMedia(ctx context.Context) error
	SetBootOnce(ctx context.Context, target, mode string) error // "Cd", "UEFI"|"Legacy"
	ClearBootOverride(ctx context.Context) error
	Reset(ctx context.Context, resetType string) error
}

// ImageStore builds the per-machine installer image Install attaches, and
// removes it once the machine no longer needs it.
type ImageStore interface {
	Build(ctx context.Context, s Spec) (url, token string, err error)
	Remove(ctx context.Context, token string) error
}

// NodeChecker answers whether the named node is Ready in the target cluster
// -- which, when Spec.Cluster.Mode is ClusterInit, is not the cluster Hearthrack
// itself runs in.
//
// A nil kubeconfig means: check the cluster Hearthrack itself is running in,
// rather than the one this installation just started. That is the case for
// Spec.Cluster.Mode == ClusterJoin, where the joined node becomes part of an
// existing cluster and Join produces no kubeconfig of its own for it.
type NodeChecker interface {
	NodeReady(ctx context.Context, kubeconfig []byte, name string) (bool, error)
}

// Deps are the collaborators Install drives.
type Deps struct {
	BMC    BMC
	Images ImageStore
	SSH    SSHClient
	Nodes  NodeChecker
	Report func(Phase) // called on entering each phase; may be nil
	// ReportToken is called once, with the image token, as soon as an image
	// exists -- and never if the build failed, because then there is
	// nothing to report about.
	//
	// It is the ONE thing this package tells a caller beyond the phase, and
	// it is write-only on purpose: the token is what a caller needs to ask
	// provisiond how the installation is reporting itself. There is no
	// matching read here, and there must not be one. Install must not be
	// able to see what a machine has claimed about its own progress; only
	// WaitForOurSystem, which proves identity, may end this phase.
	//
	// May be nil.
	ReportToken func(token string)
	// BeforeMediaAttached is asked once, after the image is built and
	// before MediaAttached -- the last point at which the machine is still
	// as it was: nothing inserted, no boot override, no reset. An error
	// stops Install there, failed in Preparing. It is how a caller re-checks
	// a precondition that may have changed since it first checked it (a
	// join's node-password Secret, re-created by an old agent still
	// running). May be nil.
	BeforeMediaAttached func(ctx context.Context) error
}

// NodeUser is the account the installer creates on every machine: the caller's
// SSH key, passwordless sudo, no password.
const NodeUser = "hearthrack"

// legacyNodeUser is what installers before the rename created. Existing nodes
// keep it, and a seed served by an older provisiond still creates it, so Dial
// tries it when NodeUser is refused.
const legacyNodeUser = "frame"

// Options configures one Install call.
type Options struct {
	BootMode      string // "UEFI" or "Legacy"; never inherited from the machine
	SSHUser       string // NodeUser
	SSHKey        []byte // the private half; never enters an image
	NodeAddress   string // the address the installed system answers on
	ConfirmSerial string // must equal BMC.Serial(); the destructive guard
	PhaseTimeout  map[Phase]time.Duration
	Poll          time.Duration
}

// Result is what Install produces, win or lose: the phase it ended in, and
// -- on failure -- the phase it failed in, so the caller can say where
// without re-deriving it from the returned error.
type Result struct {
	Phase       Phase
	FailedPhase Phase
	HostKey     string
	Kubeconfig  []byte
	NodeName    string
}
