package provision

import (
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

// markerPath is where the installed system records which installation produced
// it. Hearthrack reads it over SSH before believing the machine is its own.
const markerPath = "/etc/hearthrack-install-uid"

// lockedPasswordHash is the NodeUser account's password as subiquity's identity
// section requires one: a crypt(3) hash "conforming to what passwd requires".
// It is the SHA-512 hash of 48 random bytes that were discarded the moment it
// was computed, so no password opens it. Hearthrack logs in with its key only;
// `ssh.allow-pw` is off.
//
// The hash is what keeps the account shut, not the lock -- or not the
// install-time lock alone. The late-command `passwd -l` does lock it in
// /target, but subiquity also writes the user into
// /etc/cloud/cloud.cfg.d/99-installer.cfg with `lock_passwd: false`, and
// cloud-init's users_groups module runs `passwd -u` on it on first boot (seen
// in the QEMU rehearsal: `passwd -S` read P after the first boot). So a
// second late-command (relockCommand) leaves a runcmd that locks it again;
// runcmd runs after users_groups, in the same first boot.
//
// identity rather than cloud-init user-data because identity creates the user
// DURING the install, where late-commands can see it; user-data users only
// appear on first boot.
const lockedPasswordHash = "$6$RqkZHWLekUnwUvem$NpQkV0V.Whw0jxqSQxY/D2/HstLVk8T.QSY0UxlJbolWFfqb84.szv0vflKVeFgAhrkHxwtNtlSFZXXxYR2jf1"

// diskPlaceholders are what storage.config names the disks by until
// early-commands resolve them. The spec names disks by /dev/disk/by-id/wwn-…,
// which carries no serial for subiquity's `match: {serial: …}` to use, and
// udev's ID_SERIAL behind an HBA is not known ahead of time. So the rendered
// document says a placeholder path, and an early-command rewrites
// /autoinstall.yaml -- which subiquity re-reads after early-commands, as its
// reference documents -- with `readlink -f` of each by-id path.
//
// Distinct letters, not indexes: /dev/hearthrack-disk-1 is a prefix of
// /dev/hearthrack-disk-10, and a sed rewriting the first would corrupt the second.
var diskPlaceholders = []string{"/dev/hearthrack-disk-a", "/dev/hearthrack-disk-b"}

// The two boot modes Options.BootMode accepts (install.go's validateOptions)
// and the renderer lays disks out for.
const (
	bootUEFI   = "UEFI"
	bootLegacy = "Legacy"
)

// hostnameShape is an RFC 1123 label, lowercase: the name becomes the
// Kubernetes node name, which refuses uppercase, and it lands in YAML and in
// /etc/hosts, where anything else is either refused later or silently wrong.
var hostnameShape = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// uidShape is what an install UID is allowed to look like: the controller and
// `hearthrack bootstrap` generate UUID-shaped values. Anything else is refused,
// because it is written into a shell command and a file on the target.
var uidShape = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// ValidateSpec runs every refusal RenderAutoinstall makes that depends only on
// the Spec. The build API calls it before anything is fetched, Install calls it
// before the machine is touched, and RenderAutoinstall calls it too -- one list
// of refusals, not three that drift.
func ValidateSpec(s Spec) error {
	_, err := validate(s)
	return err
}

// validated is what validate derives while checking, so the renderer never
// parses the address a second time and, eventually, differently.
type validated struct {
	cidr string
	// dhcp is true when the spec leaves the address to DHCP; cidr is then empty.
	dhcp bool
	// macs are the bond members, or the VLAN's parent port, normalized to
	// lower case; empty when the network declares neither.
	macs []string
}

func validate(s Spec) (validated, error) {
	if !uidShape.MatchString(s.UID) {
		return validated{}, fmt.Errorf("spec: UID %q must be 1-64 letters, digits or dashes; without it the installed system could not be told apart from any other machine at that address", s.UID)
	}
	if !hostnameShape.MatchString(s.Hostname) {
		return validated{}, fmt.Errorf("spec: hostname %q must be a lowercase RFC 1123 label (letters, digits, dashes, 1-63 characters); it becomes the node name", s.Hostname)
	}
	if s.BootMode != bootUEFI && s.BootMode != bootLegacy {
		return validated{}, fmt.Errorf("spec: boot mode %q must be exactly \"UEFI\" or \"Legacy\"; the disk layout differs between the two", s.BootMode)
	}
	if err := checkPublicKeyOnly(s.SSHPublicKey); err != nil {
		return validated{}, err
	}
	if err := validateU2FKeys(s.U2FKeys); err != nil {
		return validated{}, err
	}
	if err := validateRole(s.Role); err != nil {
		return validated{}, err
	}
	if err := validateKeyboard(s.Keyboard); err != nil {
		return validated{}, err
	}
	if s.NodeZero && s.Role != RoleControlPlane && s.Role != RoleControlPlaneCeph {
		return validated{}, fmt.Errorf("spec: only a control-plane role can start a new cluster, not %q", s.Role)
	}

	if err := validateConsole(s); err != nil {
		return validated{}, err
	}

	if s.Network.DHCP {
		if err := validateDHCP(s.Network); err != nil {
			return validated{}, err
		}
		if err := validateLayout(s.Layout); err != nil {
			return validated{}, err
		}
		return validated{dhcp: true}, nil
	}

	addr, ipnet, err := net.ParseCIDR(s.Network.Address)
	if err != nil {
		return validated{}, fmt.Errorf("network address %q: %w", s.Network.Address, err)
	}
	if addr.To4() == nil {
		return validated{}, fmt.Errorf("network address %q: must be IPv4", s.Network.Address)
	}
	gw := net.ParseIP(s.Network.Gateway)
	if gw == nil {
		return validated{}, fmt.Errorf("network gateway %q is not an IP address", s.Network.Gateway)
	}
	// The kernel routes to its own address over lo: netplanPin would read
	// `dev lo` and pin the installed system's only stanza to loopback.
	if gw.Equal(addr) {
		return validated{}, fmt.Errorf("network gateway %q is the machine's own address", s.Network.Gateway)
	}
	// Off the subnet, the default route has no on-link next hop: the installed
	// system comes up with an address and no way off its segment. Contains is
	// false for an IPv6 gateway too, which the IPv4-only address rules out.
	if !ipnet.Contains(gw) {
		return validated{}, fmt.Errorf("network gateway %q is outside %s, the subnet of the machine's address", s.Network.Gateway, ipnet)
	}
	// Refused, not defaulted: with no resolver the installer cannot reach the
	// archive `updates: security` fetches from, and a guessed resolver (the
	// gateway) turns "you did not say" into a failure one layer later.
	if len(s.Network.DNS) == 0 {
		return validated{}, fmt.Errorf("network DNS: at least one resolver is required")
	}
	for _, dns := range s.Network.DNS {
		if net.ParseIP(dns) == nil {
			return validated{}, fmt.Errorf("network DNS %q is not an IP address", dns)
		}
	}
	macs, err := validateLinks(s.Network)
	if err != nil {
		return validated{}, err
	}

	if err := validateLayout(s.Layout); err != nil {
		return validated{}, err
	}

	ones, _ := ipnet.Mask.Size()
	return validated{cidr: fmt.Sprintf("%s/%d", addr, ones), macs: macs}, nil
}

// consoleNameShape is a DNS name of two labels or more, lower case. Its last label
// starts with a letter, so an IP address does not pass: passkeys need a name. It is
// strict because the name lands in manifests and a script on the installed system.
var consoleNameShape = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validateConsole(s Spec) error {
	if s.ConsoleName == "" {
		if s.PublishConsole {
			return fmt.Errorf("spec: publishing the console on the network needs a console name: without one it has no HTTPS")
		}
		return nil
	}
	if !s.NodeZero {
		return fmt.Errorf("spec: a console name only makes sense on a machine that starts a new cluster")
	}
	if len(s.ConsoleName) > 253 || !consoleNameShape.MatchString(s.ConsoleName) {
		return fmt.Errorf("spec: console name %q must be a full DNS name in lower case, such as console.example.com (not an IP address, no https://, no port)", s.ConsoleName)
	}
	return nil
}

// validateLayout is the disk half of validate, shared by the static and the
// DHCP paths.
func validateLayout(l Layout) error {
	want := map[LayoutKind]int{LayoutSingleDisk: 1, LayoutMirror: 2}[l.Kind]
	if want == 0 {
		return fmt.Errorf("layout %q: unknown kind", l.Kind)
	}
	if len(l.Disks) != want {
		return fmt.Errorf("layout %s: needs exactly %d disks, got %d", l.Kind, want, len(l.Disks))
	}
	return validateDisks(l.Disks)
}

// validateDHCP refuses a network that says DHCP and also names what DHCP
// would decide: two sources for one address is a spec whose outcome depends on
// which one the reader believed.
func validateDHCP(n Network) error {
	if n.Address != "" || n.Gateway != "" || len(n.DNS) != 0 {
		return fmt.Errorf("network dhcp: address, gateway and dns must be empty; the DHCP server decides them")
	}
	if declaresLinks(n) {
		return fmt.Errorf("network dhcp: a bond or a VLAN needs a declared address; use a static network")
	}
	return nil
}

// The document, as Go types. Marshalled, never templated: no value a spec
// carries can change the document's structure, whatever characters it holds.
type userData struct {
	Autoinstall autoinstall `yaml:"autoinstall"`
}

type autoinstall struct {
	Version          int               `yaml:"version"`
	InteractiveSects []string          `yaml:"interactive-sections"`
	RefreshInstaller map[string]bool   `yaml:"refresh-installer"`
	Updates          string            `yaml:"updates"`
	Apt              map[string]string `yaml:"apt"`
	Packages         []string          `yaml:"packages,omitempty"`
	Locale           string            `yaml:"locale"`
	Keyboard         map[string]string `yaml:"keyboard"`
	Network          netplan           `yaml:"network"`
	Storage          storage           `yaml:"storage"`
	Identity         identity          `yaml:"identity"`
	SSH              sshSection        `yaml:"ssh"`
	EarlyCommands    []string          `yaml:"early-commands"`
	LateCommands     []string          `yaml:"late-commands"`
	ErrorCommands    []string          `yaml:"error-commands"`
	Shutdown         string            `yaml:"shutdown"`
}

type netplan struct {
	Version   int            `yaml:"version"`
	Ethernets map[string]any `yaml:"ethernets"`
	Bonds     map[string]any `yaml:"bonds,omitempty"`
	VLANs     map[string]any `yaml:"vlans,omitempty"`
}

type ethernet struct {
	Match       map[string]string   `yaml:"match"`
	Optional    bool                `yaml:"optional"`
	DHCP4       bool                `yaml:"dhcp4"`
	Addresses   []string            `yaml:"addresses,omitempty"`
	Routes      []map[string]string `yaml:"routes,omitempty"`
	Nameservers map[string][]string `yaml:"nameservers,omitempty"`
}

type storage struct {
	Swap   map[string]int   `yaml:"swap"`
	Config []map[string]any `yaml:"config"`
}

type identity struct {
	Hostname string `yaml:"hostname"`
	Username string `yaml:"username"`
	Realname string `yaml:"realname"`
	Password string `yaml:"password"`
}

type sshSection struct {
	InstallServer  bool     `yaml:"install-server"`
	AllowPW        bool     `yaml:"allow-pw"`
	AuthorizedKeys []string `yaml:"authorized-keys"`
}

// RenderAutoinstall turns a Spec into the NoCloud user-data subiquity installs
// from. It refuses rather than emits when something is wrong, because the two
// ways this goes badly are silent: an image carrying secret material, and an
// installation that wipes a disk nobody named.
//
// beaconBase and token are where the machine reports progress. An empty
// beaconBase renders no beacon commands at all -- the cold-start path
// (`hearthrack bootstrap`) has nothing reading a beacon.
func RenderAutoinstall(s Spec, beaconBase, token string) (string, error) {
	v, err := validate(s)
	if err != nil {
		return "", err
	}
	if err := ValidateBeaconBase(beaconBase); err != nil {
		return "", err
	}

	early := []string{
		// First, before anything is probed or wiped: a failing early-command
		// aborts the install, which is what makes this a guard. The early
		// beacon comes after it, so a refused machine never reports `early`;
		// subiquity runs error-commands on the abort, so it reports `failed`.
		fmt.Sprintf("if ! ( %s ); then echo 'HEARTHRACK: named disk is not the expected size, refusing' > /dev/console; exit 1; fi",
			diskSizeAssertion(s.Layout)),
		diskResolution(s.Layout),
	}
	if len(v.macs) > 0 {
		early = append(early, macGuard(v.macs, "/sys/class/net"))
	}
	late := []string{
		"echo '" + NodeUser + " ALL=(ALL) NOPASSWD:ALL' > /target/etc/sudoers.d/" + NodeUser + " && chmod 440 /target/etc/sudoers.d/" + NodeUser,
		fmt.Sprintf("echo '%s' > /target%s && chmod 444 /target%s", s.UID, markerPath, markerPath),
		// Written by Hearthrack, not left to subiquity: join.go reads the new
		// cluster's kubeconfig over sudo, and without a 127.0.1.1 line for the
		// machine's own name every sudo prints "unable to resolve host".
		fmt.Sprintf("echo '%[1]s' > /target/etc/hostname && (grep -qx '127.0.1.1 %[1]s' /target/etc/hosts || echo '127.0.1.1 %[1]s' >> /target/etc/hosts)", s.Hostname),
		"curtin in-target --target=/target -- passwd -l " + NodeUser,
		relockCommand(targetRoot),
	}
	if s.Role != "" {
		late = slices.Insert(late, len(late)-1, writeFileCommand(targetRoot+rolePath, s.Role+"\n"))
	}
	if s.NodeZero {
		late = slices.Insert(late, len(late)-1, nodeZeroCommand(liveMedium, targetRoot))
		if s.ConsoleName != "" {
			// Read by node-zero.sh at the first boot.
			late = slices.Insert(late, len(late)-1, writeFileCommand(targetRoot+nodeZeroInstalled+"/console.conf",
				fmt.Sprintf("name=%s\npublish=%t\n", s.ConsoleName, s.PublishConsole)))
		}
	}
	var packages []string
	if len(s.U2FKeys) > 0 {
		// Installed from the archive during the install, before late-commands
		// run: an unreachable archive fails the install, which is wanted -- a
		// node that was asked for a console key login and has none must not
		// come up looking finished.
		packages = []string{"libpam-u2f"}
		late = slices.Insert(late, len(late)-1, u2fConsoleLogin(s.U2FKeys, targetRoot))
	}
	// DHCP: subiquity copies the live system's en* stanza, which already asks
	// for DHCP, so there is nothing to pin. A static network is pinned to the
	// one port that reached the gateway, by MAC.
	if !v.dhcp {
		late = slices.Insert(late, len(late)-1, installedNetwork(v, s, targetRoot))
	}
	errs := []string{}
	if strings.TrimSpace(beaconBase) != "" {
		early = append(early,
			BeaconSend(beaconBase, token, CheckpointEarly),
			BeaconHeartbeat(beaconBase, token, CheckpointEarly))
		late = append(late, BeaconSend(beaconBase, token, CheckpointLate))
		errs = append(errs, BeaconSend(beaconBase, token, CheckpointFailed))
	}

	doc := userData{Autoinstall: autoinstall{
		Version:          1,
		InteractiveSects: []string{},
		RefreshInstaller: map[string]bool{"update": false},
		// autoinstall has no "none". security is explicit rather than
		// defaulted, so the choice shows: the install reaches the archive,
		// and the kernel installed can be newer than the ISO's.
		Updates:  "security",
		Apt:      map[string]string{"fallback": "offline-install"},
		Packages: packages,
		Locale:   "en_US.UTF-8",
		Keyboard: map[string]string{"layout": keyboardOrUS(s.Keyboard)},
		Network:  liveNetwork(v, s),
		Storage: storage{
			// No swap: the node runs kubelet.
			Swap:   map[string]int{"size": 0},
			Config: storageConfig(s.Layout, s.BootMode),
		},
		Identity: identity{Hostname: s.Hostname, Username: NodeUser, Realname: "Hearthrack", Password: lockedPasswordHash},
		SSH: sshSection{
			InstallServer:  true,
			AllowPW:        false,
			AuthorizedKeys: []string{strings.TrimSpace(s.SSHPublicKey)},
		},
		EarlyCommands: early,
		LateCommands:  late,
		ErrorCommands: errs,
		Shutdown:      "reboot",
	}}

	b, err := yaml.Marshal(doc)
	if err != nil {
		return "", err
	}
	return "#cloud-config\n" + string(b), nil
}

// targetRoot is where subiquity mounts the installed system while
// late-commands run. A parameter of the command builders below rather than a
// literal inside them, so the tests can run those commands against a
// temporary directory.
const targetRoot = "/target"

// liveMedium is where the live system mounts the installer medium.
const liveMedium = "/cdrom"

// NodeZeroBundle is where the guided-installer medium carries the node-zero
// bundle, and nodeZeroInstalled where the installed system keeps it.
const (
	NodeZeroBundle    = "/hearthrack/node-zero"
	nodeZeroInstalled = "/opt/hearthrack/node-zero"
)

// nodeZeroCommand copies the node-zero bundle onto the target and enables its
// first-boot unit (a link in multi-user.target.wants, which is all `systemctl
// enable` does for it). The copy is root's and not group- or world-writable: the
// medium carries the builder's uid, and node-zero.sh runs as root. Refuses (exit 1, install aborted) when the medium
// carries no bundle: a node asked to start the cluster must not come up as a
// plain machine that looks finished. medium and target are parameters for the
// tests.
func nodeZeroCommand(medium, target string) string {
	return fmt.Sprintf("[ -f '%[1]s/node-zero.sh' ] || { echo 'HEARTHRACK: this image carries no node-zero bundle, refusing' > /dev/console; exit 1; }; "+
		"mkdir -p '%[2]s' '%[3]s/etc/systemd/system/multi-user.target.wants' && cp -R '%[1]s/.' '%[2]s/' && "+
		"chown -R 0:0 '%[2]s' && chmod -R go-w '%[2]s' && "+
		"cp '%[1]s/hearthrack-node-zero.service' '%[1]s/hearthrack-console.service' '%[3]s/etc/systemd/system/' && "+
		"ln -sf /etc/systemd/system/hearthrack-node-zero.service '%[3]s/etc/systemd/system/multi-user.target.wants/hearthrack-node-zero.service'",
		medium+NodeZeroBundle, target+nodeZeroInstalled, target)
}

// writeFileCommand writes content to path, world-readable (0644): everything
// Hearthrack writes this way is configuration, never a secret. The content
// travels base64-encoded: the alphabet has no quote, no backslash, no $ and
// no newline, so whatever the content holds it cannot leave the single-quoted
// shell word it sits in. base64 is coreutils, present in the live system.
func writeFileCommand(path, content string) string {
	return fmt.Sprintf("echo '%s' | base64 -d > '%s' && chmod 644 '%s'",
		base64.StdEncoding.EncodeToString([]byte(content)), path, path)
}

// relockCommand leaves a cloud-init config on the target whose runcmd locks
// NodeUser again on first boot, after users_groups has unlocked it (see
// lockedPasswordHash). 99-zz sorts after subiquity's 99-installer.cfg.
//
// Not proven: that 99-installer.cfg carries no runcmd of its own. cloud.cfg.d
// files merge top-level keys by replacement, so if it ever did, this file
// would silently replace it. The rehearsal's 99-installer.cfg had none.
func relockCommand(target string) string {
	b, err := yaml.Marshal(map[string][][]string{"runcmd": {{"passwd", "-l", NodeUser}}})
	if err != nil {
		panic(err) // a constant map; cannot fail
	}
	return writeFileCommand(target+"/etc/cloud/cloud.cfg.d/99-zz-hearthrack-lock.cfg", string(b))
}

// quoted marshals as a double-quoted YAML scalar. The MAC placeholder needs
// it: a MAC written plain (52:54:00:…) is a base-60 integer to a YAML 1.1
// reader.
type quoted string

func (q quoted) MarshalYAML() (any, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Value: string(q)}, nil
}

// The two placeholders netplanPin's shell substitutes. Neither can occur in
// any other part of the document: everything else in it is an IP address or
// a fixed key.
const (
	macPlaceholder = "HEARTHRACK_PIN_MAC"
	devPlaceholder = "HEARTHRACK_PIN_DEV"
)

type pinnedEthernet struct {
	Match       map[string]quoted   `yaml:"match"`
	SetName     quoted              `yaml:"set-name"`
	DHCP4       bool                `yaml:"dhcp4"`
	Addresses   []string            `yaml:"addresses"`
	Routes      []map[string]string `yaml:"routes"`
	Nameservers map[string][]string `yaml:"nameservers"`
}

// netplanPin is the late-command that replaces the installed system's netplan
// with one stanza for one port: the port the live system reaches the gateway
// through, matched by its MAC. Without it the installed system keeps the live
// system's `en*` stanza, and every port that gains a carrier later -- a second
// cable, a port that comes up after the first boot -- gets the same address
// and a second default route.
//
// The port is read from the kernel (`ip route get <gateway>`), its MAC from
// sysClassNet, and both are shape-checked in the shell before use: nothing
// read on the machine reaches the file unchecked, and nothing from the spec
// reaches the shell except the gateway (validated as an IP address) and the
// base64 of a marshalled document. Refuses (exit 1, install aborted) when
// either cannot be read -- an installed system with no address is worse than
// an install that says why it stopped.
//
// Before writing its own file it removes what would bring the en* stanza
// back: every *.yaml in /etc/netplan, not a list of names -- netplan merges
// them all, and subiquity has used at least two (00-installer-config.yaml when
// it owns /etc/netplan, 50-cloud-init.yaml when cloud-init does, which is
// 24.04's case) -- and 90-installer-network.cfg, the cloud-init config
// 50-cloud-init.yaml is rendered from on first boot. And it disables
// cloud-init's network rendering, or cloud-init, finding no config at all,
// would fall back to DHCP on the first port it sees.
//
// target and sysClassNet are parameters so the tests can run this against
// temporary directories; RenderAutoinstall passes /target and /sys/class/net.
func netplanPin(v validated, s Spec, target, sysClassNet string) string {
	doc := map[string]any{"network": map[string]any{
		"version": 2,
		"ethernets": map[string]pinnedEthernet{"hearthrack0": {
			Match:       map[string]quoted{"macaddress": macPlaceholder},
			SetName:     devPlaceholder,
			DHCP4:       false,
			Addresses:   []string{v.cidr},
			Routes:      []map[string]string{{"to": "default", "via": s.Network.Gateway}},
			Nameservers: map[string][]string{"addresses": s.Network.DNS},
		}},
	}}
	b, err := yaml.Marshal(doc)
	if err != nil {
		panic(err) // plain maps, strings and bools; cannot fail
	}
	pinned := target + "/etc/netplan/60-hearthrack.yaml"
	refuse := func(why string) string {
		return fmt.Sprintf("echo 'HEARTHRACK: %s, refusing' > /dev/console; exit 1", why)
	}
	return strings.Join([]string{
		fmt.Sprintf("dev=$(ip -o route get '%s' 2>/dev/null | sed -n 's/.* dev \\([^ ]*\\).*/\\1/p')", s.Network.Gateway),
		fmt.Sprintf("case \"$dev\" in ''|.*|*[!A-Za-z0-9_.-]*) %s;; esac", refuse("no port carries the route to "+s.Network.Gateway)),
		// validate refuses a gateway equal to the host's address, which is
		// what routes over lo; checked here too, since the kernel is what
		// answers and a pin to lo leaves the installed system unreachable.
		fmt.Sprintf("[ \"$dev\" != lo ] || { %s; }", refuse("the route to "+s.Network.Gateway+" goes over loopback")),
		fmt.Sprintf("mac=$(cat '%s'/\"$dev\"/address 2>/dev/null)", sysClassNet),
		// All zeroes is lo's MAC and a hardware-less port's: well-shaped, and
		// matching it pins nothing a reboot will find.
		"case \"$mac\" in 00:00:00:00:00:00) " + refuse("the gateway port has no hardware address") + ";; " +
			strings.Repeat("[0-9a-f][0-9a-f]:", 5) + "[0-9a-f][0-9a-f]) ;; *) " + refuse("no MAC address for the gateway port") + ";; esac",
		// The glob stays outside the quotes so the shell expands it; with no
		// match it stays literal, and rm -f ignores a name that is not there.
		fmt.Sprintf("rm -f '%s/etc/netplan/'*.yaml '%s' && echo '%s' | base64 -d | sed \"s/%s/$mac/; s/%s/$dev/\" > '%s' && chmod 600 '%s' && %s",
			target, target+"/etc/cloud/cloud.cfg.d/90-installer-network.cfg",
			base64.StdEncoding.EncodeToString(b), macPlaceholder, devPlaceholder, pinned, pinned,
			writeFileCommand(target+"/etc/cloud/cloud.cfg.d/99-zz-hearthrack-network.cfg", "network: {config: disabled}\n")),
	}, "; ")
}

// diskResolution rewrites each placeholder in /autoinstall.yaml with the
// kernel path its by-id link resolves to. It refuses (exit 1, install aborted,
// nothing wiped) if a link resolves to no block device, or if two links
// resolve to the same one: validateDisks compares names, and two different
// names can still be one disk -- a mirror of a disk with itself installs,
// boots, and has no redundancy at all.
//
// Every disk is resolved and compared before the first rewrite, so a refusal
// leaves /autoinstall.yaml as it was rather than half-rewritten.
func diskResolution(l Layout) string {
	parts := make([]string, 0, 2*len(l.Disks)+1)
	for i, d := range l.Disks {
		parts = append(parts, fmt.Sprintf(
			"p%[1]d=$(readlink -f '%[2]s') && [ -b \"$p%[1]d\" ] || { echo 'HEARTHRACK: %[2]s is not a block device, refusing' > /dev/console; exit 1; }",
			i, d.ByID))
	}
	for i := 1; i < len(l.Disks); i++ {
		parts = append(parts, fmt.Sprintf(
			"[ \"$p0\" != \"$p%[1]d\" ] || { echo 'HEARTHRACK: %[2]s and %[3]s are the same disk, refusing' > /dev/console; exit 1; }",
			i, l.Disks[0].ByID, l.Disks[i].ByID))
	}
	for i := range l.Disks {
		parts = append(parts, fmt.Sprintf("sed -i \"s#%s#$p%d#g\" /autoinstall.yaml", diskPlaceholders[i], i))
	}
	return strings.Join(parts, "; ")
}

// storageConfig is the curtin storage for a layout. Disks not listed here are
// not touched: curtin only wipes what storage.config references.
//
// UEFI: an ESP on each disk, grub_device on the ESP partitions, so either
// disk boots alone. Legacy: a bios_grub partition on each disk, grub_device on
// the disks. Mirror: both disks wiped recursively -- the live system
// auto-assembles leftover md arrays -- and / on md0 over the two root
// partitions.
func storageConfig(l Layout, bootMode string) []map[string]any {
	uefi := bootMode == bootUEFI
	var cfg []map[string]any
	roots := make([]string, 0, len(l.Disks))
	for i := range l.Disks {
		id := fmt.Sprintf("disk%d", i)
		disk := map[string]any{"type": "disk", "id": id, "path": diskPlaceholders[i],
			"ptable": "gpt", "wipe": "superblock-recursive", "preserve": false}
		var boot map[string]any
		if uefi {
			boot = map[string]any{"type": "partition", "id": id + "-esp", "device": id, "number": 1,
				"size": "1G", "flag": "boot", "grub_device": true, "wipe": "superblock", "preserve": false}
		} else {
			disk["grub_device"] = true
			boot = map[string]any{"type": "partition", "id": id + "-biosgrub", "device": id, "number": 1,
				"size": "1M", "flag": "bios_grub", "preserve": false}
		}
		root := map[string]any{"type": "partition", "id": id + "-root", "device": id, "number": 2,
			"size": -1, "wipe": "superblock", "preserve": false}
		cfg = append(cfg, disk, boot, root)
		roots = append(roots, id+"-root")
		if uefi {
			cfg = append(cfg, map[string]any{"type": "format", "id": id + "-esp-fs", "volume": id + "-esp", "fstype": "fat32"})
		}
	}
	rootVolume := roots[0]
	if l.Kind == LayoutMirror {
		cfg = append(cfg, map[string]any{"type": "raid", "id": "md0", "name": "md0", "raidlevel": "raid1", "devices": roots, "preserve": false})
		rootVolume = "md0"
	}
	cfg = append(cfg,
		map[string]any{"type": "format", "id": "root-fs", "volume": rootVolume, "fstype": "ext4"},
		map[string]any{"type": "mount", "id": "root-mnt", "device": "root-fs", "path": "/"})
	if uefi {
		// Only the first ESP is mounted; the second is formatted and carries
		// grub via grub_device, as a boot path for when the first disk is gone.
		cfg = append(cfg, map[string]any{"type": "mount", "id": "esp-mnt", "device": "disk0-esp-fs", "path": "/boot/efi"})
	}
	return cfg
}

// checkShellValue refuses what breaks the context every interpolated value
// lands in: a single-quoted shell word inside an early- or late-command,
// where a quote or a backslash ends the word and the rest becomes commands run
// as root. The YAML around it is marshalled, so YAML is not this function's
// concern.
func checkShellValue(field, v string) error {
	if strings.ContainsAny(v, "\n\r") {
		return fmt.Errorf("%s: must not contain a newline", field)
	}
	if strings.ContainsAny(v, "'\\") {
		return fmt.Errorf("%s: must not contain a quote or a backslash; this value is interpolated into a shell command in the installer", field)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s: must not contain control characters", field)
		}
	}
	return nil
}

// checkPublicKeyOnly keeps private key material out of the served document,
// which travels over an unauthenticated HTTP path. ssh.ParseAuthorizedKey is
// not that guard on its own: handed a whole key file it finds the public line,
// ignores the private one, and returns no error. The single-line rule is what
// closes it.
func checkPublicKeyOnly(key string) error {
	k := strings.TrimSpace(key)
	if n := utf8.RuneCountInString(k); n == 0 || n > 1024 {
		return fmt.Errorf("ssh key: must be between 1 and 1024 characters, got %d", n)
	}
	if strings.Contains(k, "PRIVATE KEY") {
		return fmt.Errorf("ssh key: this is private key material, which must never enter an installer image")
	}
	if strings.ContainsAny(k, "\n\r") {
		return fmt.Errorf("ssh key: must be one key on one line; a second line is a second key")
	}
	_, comment, options, _, err := ssh.ParseAuthorizedKey([]byte(k))
	if err != nil {
		return fmt.Errorf("ssh key: not a usable authorized_keys line: %w", err)
	}
	// An options prefix (command=, no-pty…) would run as NodeUser, who has
	// NOPASSWD:ALL.
	if len(options) != 0 {
		return fmt.Errorf("ssh key: carries authorized_keys options (%q); this value must be a bare key", strings.Join(options, ","))
	}
	// Two keys on one line: the parser folds the second into the first one's
	// comment field.
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(comment))); err == nil {
		return fmt.Errorf("ssh key: more than one key in this value; the second is hidden in the first one's comment field")
	}
	return nil
}
