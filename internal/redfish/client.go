/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package redfish is a hand-written client for the handful of Redfish
// resources this operator needs from an HPE iLO4 baseboard management
// controller: the system document, chassis thermal/power telemetry, the
// manager (BMC) firmware version, the integrated management log, and the
// processor/memory/network component inventory. It is net/http and
// encoding/json only, by design: a general-purpose Redfish library buys
// breadth across vendors this lot doesn't need, at the cost of tolerance for
// the specific fields an iLO4 omits, which this package gets for free from
// pointer decoding instead.
//
// This package has no dependency on the Kubernetes API types — it is usable
// and testable standalone. Mapping a Snapshot onto a CRD's status is a
// caller's concern.
//
// client.go holds the transport layer (HTTP, auth, error mapping) and the
// public API. The resource-walking helpers that decode each Redfish document
// into this package's value types live in decode.go.
package redfish

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
)

// errNotFound is returned by do/get when a resource answers 404. It is not
// exported: callers outside this package only ever see ErrAuth, ErrTLS,
// ErrUnsupported, or a plain wrapped error. Inside the package it lets Probe
// tell "this firmware doesn't expose this resource" apart from every other
// failure.
var errNotFound = errors.New("redfish: resource not found")

// errBadRequest is returned by do/get when a resource answers 400. Unlike
// every other non-2xx status, do still decodes the body into out (best
// effort) before returning it: a 400 body on this BMC is itself structured
// diagnostic data, not an error page — see decode_log.go's
// discoverMaxLogPage, which deliberately requests a page number it knows to
// be out of range specifically to read the real maximum back out of the
// iLO4's Base.0.10.QueryParameterOutOfRange response body.
var errBadRequest = errors.New("redfish: bad request")

// Client is what the controller talks to a BMC through. Probe returns one
// complete snapshot; the other three methods are the write-side actions the
// operator needs (power control, log hygiene, physical identification).
type Client interface {
	Probe(ctx context.Context) (*Snapshot, error)
	Reset(ctx context.Context, resetType string) error
	ClearLog(ctx context.Context) error
	SetIndicatorLED(ctx context.Context, on bool) error
	// Logout ends the Redfish session this client holds, if any. It is a
	// no-op for a client built without WithSessionReuse, or one that has not
	// logged in yet.
	Logout(ctx context.Context) error
}

type client struct {
	baseURL    string
	username   string
	password   string
	tlsConfig  *tls.Config
	httpClient *http.Client

	// session is nil unless the client was built WithSessionReuse; see
	// session.go.
	session *sessionState
}

// Option configures a Client built by New.
type Option func(*client)

// New builds a Client. tlsConfig controls certificate verification for the
// connection to the BMC; pass &tls.Config{InsecureSkipVerify: true} for a
// self-signed BMC certificate, or a config with a configured RootCAs to trust
// a specific CA. An iLO4 is slow to answer under load, so the client's
// timeout is a generous 20 seconds rather than Go's default of none.
//
// Without options every request carries Basic auth, which an iLO4 turns
// into one implicit login and one logout per request, each written to its
// event log (see session.go). WithSessionReuse is the option a long-lived
// poller wants.
func New(baseURL, username, password string, tlsConfig *tls.Config, opts ...Option) Client {
	c := &client{
		baseURL:   strings.TrimSuffix(baseURL, "/"),
		username:  username,
		password:  password,
		tlsConfig: tlsConfig,
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				// An iLO 4 drops kept-alive connections without Connection: close;
				// a PATCH/POST written on such a reused connection fails with EOF
				// and net/http does not retry it. One connection per request.
				DisableKeepAlives: true,
				TLSClientConfig:   tlsConfig,
			},
		},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// do issues one HTTP request against the BMC and maps transport/HTTP
// failures onto this package's sentinel errors. The request is authenticated
// by the session token when the client reuses a session (session.go), by
// Basic auth otherwise. body, when non-nil, is marshalled as the JSON
// request body. out, when non-nil, is filled by decoding a successful
// response body.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("redfish: encode request for %s: %w", path, err)
		}
		payload = encoded
	}

	resp, err := c.send(ctx, method, path, payload)
	if err != nil {
		return err
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%s: %w", path, ErrAuth)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s: %w", path, errNotFound)
	case resp.StatusCode == http.StatusBadRequest:
		if out != nil {
			// Best-effort: a decode failure here must not mask
			// errBadRequest behind a decode error — the caller's contract is
			// "check errors.Is(err, errBadRequest), then inspect out",  not
			// "a nil error means out is populated".
			_ = json.NewDecoder(resp.Body).Decode(out)
		}
		return fmt.Errorf("%s: %w", path, errBadRequest)
	case resp.StatusCode >= 300:
		return fmt.Errorf("redfish: %s returned %s", path, resp.Status)
	}

	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("redfish: decode %s: %w", path, err)
	}
	return nil
}

// normalizePath ensures path ends with a trailing slash before it is sent to
// the BMC. Finding 4: the captured iLO4 answers a path missing its trailing
// slash with an HTTP 308 rather than the resource (e.g. GET
// /redfish/v1/Systems/1 vs .../Systems/1/). Go's http.Client follows 308 for
// both GET and POST and preserves the body, so relying on that redirect
// already works — this removes the dependency rather than fixing a bug:
// every request this package issues should ask for the resource it means,
// not for a redirect to it, regardless of whether the path came from a
// hardcoded literal or was read back out of a Redfish "@odata.id" field that
// might not carry the trailing slash on some other firmware. A path
// carrying a query string is left alone: appending "/" before "?" would ask
// for a different, wrong resource.
func normalizePath(path string) string {
	if path == "" || strings.HasSuffix(path, "/") || strings.ContainsRune(path, '?') {
		return path
	}
	return path + "/"
}

func (c *client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

func (c *client) post(ctx context.Context, path string, body any) error {
	return c.do(ctx, http.MethodPost, path, body, nil)
}

func (c *client) patch(ctx context.Context, path string, body any) error {
	return c.do(ctx, http.MethodPatch, path, body, nil)
}

// Probe reads one complete snapshot of the machine. Only a failure to read
// the service root or the system document fails the call; every resource
// after that (chassis telemetry, manager firmware, the log, the component
// inventory) is read on a best-effort basis — a 404 leaves the corresponding
// part of the snapshot at its zero value, because that is what an iLO4
// firmware that doesn't expose the resource looks like.
//
// The service root itself gets a stricter check than "a 404 is tolerable":
// a 404 on /redfish/v1/, or a root that decodes but exposes no Systems
// collection at all, means whatever answered at spec.bmc.address is not a
// Redfish service — a web server, a switch, or simply the wrong IP. That is
// an ordinary registration mistake, not a transient firmware gap the way a
// missing Chassis sub-resource further down is, so it is reported as
// ErrUnsupported rather than falling through to the generic ProbeFailed a
// JSON-decode error against the wrong kind of body would otherwise produce.
func (c *client) Probe(ctx context.Context) (*Snapshot, error) {
	root, err := c.readServiceRoot(ctx)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return nil, fmt.Errorf("redfish: %s answered no service root at /redfish/v1/: %w", c.baseURL, ErrUnsupported)
		}
		return nil, err
	}
	if root.Systems.ODataID == "" {
		return nil, fmt.Errorf("redfish: %s's service root exposes no Systems collection, not a Redfish service: %w", c.baseURL, ErrUnsupported)
	}

	systemPath, err := c.firstMember(ctx, root.Systems.ODataID)
	if err != nil {
		return nil, fmt.Errorf("redfish: resolve system: %w", err)
	}
	if systemPath == "" {
		return nil, fmt.Errorf("redfish: no system members")
	}

	var sys computerSystemJSON
	if err := c.get(ctx, systemPath, &sys); err != nil {
		return nil, fmt.Errorf("redfish: read system document: %w", err)
	}

	snap := &Snapshot{
		PowerState:          sys.PowerState,
		PostState:           sys.Oem.Hp.PostState,
		AllowableResetTypes: sys.Actions.Reset.AllowableValues,
		IndicatorLED:        sys.IndicatorLED,
		Inventory: Inventory{
			Manufacturer:   sys.Manufacturer,
			Model:          sys.Model,
			SerialNumber:   sys.SerialNumber,
			BIOSVersion:    sys.BiosVersion,
			TotalMemoryGiB: int32(math.Round(sys.MemorySummary.TotalSystemMemoryGiB)),
		},
		LogCounts: map[string]int{},
	}

	// Finding 1: the captured iLO4 replays cached Thermal/Power readings as
	// if they were live, whatever the machine's actual state — CPU1 reports
	// 40 C with Status.State "Enabled" whether the machine is off, mid-POST,
	// or finished, twenty minutes after being powered down in a room at
	// 20 C. Status.State and the reading itself cannot tell a measurement
	// from a memory (see Snapshot.SensorsTrustworthy and
	// testdata/ilo4-real/PROVENANCE.md), so trustworthiness is derived from
	// PowerState and the OEM PostState instead: powered-on is the necessary
	// condition, and PowerOff/InPost are the two states observed to still
	// serve stale data while powered on.
	//
	// An unrecognised PostState on a powered-on machine is treated as
	// trustworthy. The captured machine has no operating system installed —
	// POST stops at InPostDiscoveryComplete for lack of a boot device — so
	// the PostState a booted machine reports has never been seen. Refusing
	// every unknown value would make sensors permanently unavailable on the
	// first machine that actually boots, which is a worse failure mode than
	// occasionally trusting a state this package has not catalogued yet.
	snap.SensorsTrustworthy = snap.PowerState == "On" &&
		snap.PostState != "PowerOff" && snap.PostState != "InPost"

	// Drives come from HPE's OEM SmartStorage tree, whose root is read
	// from the system document's own Oem.Hp.links.SmartStorage.href rather
	// than assembled from a template: see
	// TestSmartStorageRootIsDiscoveredNotGuessed for why a hardcoded path
	// passes every test written against the capture and is still wrong.
	//
	// A machine with no SmartStorage tree (any non-HPE BMC) leaves Drives
	// empty and is not an error: an inventory missing a section is a
	// machine this client does not know how to read, not a probe failure,
	// and failing here would take the whole snapshot — power state,
	// sensors, event log — down with it.
	if err := c.readSmartStorage(ctx, sys.Oem.Hp.Links.SmartStorage.Href, snap); err != nil {
		return nil, fmt.Errorf("redfish: read SmartStorage: %w", err)
	}
	// No SmartStorage tree: try the DMTF storage collection instead, which
	// is how iDRAC and other non-HPE BMCs list their drives.
	if sys.Oem.Hp.Links.SmartStorage.Href == "" {
		c.readStandardStorage(ctx, sys.Storage.ODataID, snap)
	}

	if err := c.readManager(ctx, snap); err != nil {
		return nil, err
	}
	if err := c.readSensors(ctx, root.Chassis.ODataID, snap); err != nil {
		return nil, err
	}
	if err := c.readComponentInventory(ctx, systemPath, snap); err != nil {
		return nil, err
	}
	if sys.LogServices.ODataID != "" {
		if err := c.readLog(ctx, joinPath(sys.LogServices.ODataID, "IML", "Entries"), snap); err != nil {
			return nil, err
		}
	} else {
		snap.LogUnavailable = true
	}

	return snap, nil
}

// Reset POSTs a ComputerSystem.Reset action to the target the system
// document advertises. If the document has no such action, the BMC doesn't
// support it and Reset returns ErrUnsupported rather than attempting a POST
// to a guessed URL.
//
// resetType is resolved against what this machine's
// Actions.#ComputerSystem.Reset actually lists in
// ResetType@Redfish.AllowableValues before it is sent — see resolveResetType
// for why GracefulShutdown is the one value this needs to do that for
// (Finding 2).
func (c *client) Reset(ctx context.Context, resetType string) error {
	systemPath, err := c.resolveSystemPath(ctx)
	if err != nil {
		return err
	}

	var sys computerSystemJSON
	if err := c.get(ctx, systemPath, &sys); err != nil {
		return fmt.Errorf("redfish: read system document: %w", err)
	}
	target := sys.Actions.Reset.Target
	if target == "" {
		return ErrUnsupported
	}

	resolved, err := resolveResetType(resetType, sys.Actions.Reset.AllowableValues)
	if err != nil {
		return err
	}

	body := struct {
		ResetType string `json:"ResetType"`
	}{ResetType: resolved}
	return c.post(ctx, target, body)
}

// resolveResetType maps a caller's requested ResetType onto one the machine
// actually accepts. All four actions the controller can request through
// Reset (On, GracefulShutdown, ForceOff, ForceRestart) are now checked
// against this machine's own Actions#ComputerSystem.Reset AllowableValues
// before being sent, not only GracefulShutdown as this lot originally
// shipped: Findings 1 and 2 are evidence this firmware diverges from the
// DMTF spec more broadly than assumed, and a ResetType the machine doesn't
// list should be refused up front the same way GracefulShutdown already
// was, rather than sent and left for the BMC to reject.
//
// GracefulShutdown is resolved first and specially: it is not itself a
// Redfish ResetType on the captured hardware — an iLO4's
// Actions#ComputerSystem.Reset lists On, ForceOff, ForceRestart, Nmi and
// PushPowerButton and nothing else (Finding 2). PushPowerButton is the ACPI
// power-button request an installed operating system acts on, which is what
// "graceful" means in practice, so it is the substitute when
// GracefulShutdown itself is not listed. ForceOff is never substituted
// automatically: it is a hard cut, not a graceful one, and choosing it would
// silently turn a request that asked to be graceful into one that was not,
// with no way for the caller to know that happened.
//
// When AllowableValues is empty — a firmware that never populates the field
// at all, as the synthetic ilo4 test fixture does not — there is nothing to
// check a request against, so every request (including GracefulShutdown)
// passes through unchecked, exactly as this function behaved before this
// fix: refusing everything a firmware simply doesn't enumerate would make
// Reset permanently unusable against it.
func resolveResetType(requested string, allowable []string) (string, error) {
	if requested == "GracefulShutdown" && !containsString(allowable, "GracefulShutdown") {
		if containsString(allowable, "PushPowerButton") {
			return "PushPowerButton", nil
		}
		if len(allowable) == 0 {
			return requested, nil
		}
		return "", ErrUnsupported
	}
	if len(allowable) > 0 && !containsString(allowable, requested) {
		return "", ErrUnsupported
	}
	return requested, nil
}

func containsString(values []string, want string) bool {
	return slices.Contains(values, want)
}

// ClearLog POSTs a LogService.ClearLog action to the target the IML log
// service document itself advertises, discovered rather than guessed: this
// package used to build the target from a string template
// ("/redfish/v1/Systems/%s/LogServices/IML/Actions/LogService.ClearLog/"),
// but the capture publishes the real one —
// testdata/ilo4-real/systems_1_logservices_iml.json carries
// Actions.#LogService.ClearLog.target — so there is no reason to guess it
// for a destructive action. ClearLog returns ErrUnsupported when the system
// document exposes no LogServices link at all, or when the IML document it
// points at exposes no ClearLog action, rather than posting to a target
// this package assembled itself.
func (c *client) ClearLog(ctx context.Context) error {
	systemPath, err := c.resolveSystemPath(ctx)
	if err != nil {
		return err
	}

	var sys computerSystemJSON
	if err := c.get(ctx, systemPath, &sys); err != nil {
		return fmt.Errorf("redfish: read system document: %w", err)
	}
	if sys.LogServices.ODataID == "" {
		return ErrUnsupported
	}

	var svc logServiceJSON
	if err := c.get(ctx, joinPath(sys.LogServices.ODataID, "IML"), &svc); err != nil {
		if errors.Is(err, errNotFound) {
			return ErrUnsupported
		}
		return fmt.Errorf("redfish: read log service: %w", err)
	}
	target := svc.Actions.ClearLog.Target
	if target == "" {
		return ErrUnsupported
	}

	body := struct {
		Action string `json:"Action"`
	}{Action: "LogService.ClearLog"}
	return c.post(ctx, target, body)
}

// SetIndicatorLED PATCHes the system document's IndicatorLED field.
// The two IndicatorLED values SetIndicatorLED writes (Redfish also defines
// "Blinking", which Hearthrack never sets).
const (
	indicatorLEDOff = "Off"
	indicatorLEDLit = "Lit"
)

func (c *client) SetIndicatorLED(ctx context.Context, on bool) error {
	systemPath, err := c.resolveSystemPath(ctx)
	if err != nil {
		return err
	}

	state := indicatorLEDOff
	if on {
		state = indicatorLEDLit
	}
	body := struct {
		IndicatorLED string `json:"IndicatorLED"`
	}{IndicatorLED: state}
	return c.patch(ctx, systemPath, body)
}

// readSmartStorage walks HPE's OEM storage tree and fills snap.Inventory.Drives
// and snap.Inventory.StorageControllers.
//
// An empty root (no SmartStorage link on the system document) returns nil
// with no drives: see the call site. A 404 at any node of the walk — the
// root itself, the ArrayControllers collection, a controller document, its
// PhysicalDrives collection, or an individual disk document — is tolerated
// the same way: stop walking THAT branch and keep walking the siblings,
// leave Drives as it stands so far, return nil. The distinction is
// load-bearing below the collections: a single disk document that 404s must
// cost exactly that disk. Abandoning the whole walk there would drop every
// controller and drive after it, and internal/storage.Join reads a drive
// missing from the BMC's list as an os-only divergence — so one absent
// document would render every remaining disk on the machine as a
// divergence. That matches every sibling reader in this package
// (readManager, readSensors, readThermal, readPower): a tree that is
// advertised but 404s is a machine this client cannot fully read, not a
// probe failure, and failing here would take the whole snapshot — power
// state, sensors, event log — down with it for what may be a transient
// SmartStorage hiccup. Any other error (transport failure, 5xx, malformed
// JSON) still returns the error: a real failure stays a real failure.
func (c *client) readSmartStorage(ctx context.Context, root string, snap *Snapshot) error {
	if root == "" {
		return nil
	}

	var ss smartStorageDoc
	if err := c.get(ctx, root, &ss); err != nil {
		if errors.Is(err, errNotFound) {
			return nil
		}
		return fmt.Errorf("smart storage root %s: %w", root, err)
	}
	if ss.Links.ArrayControllers.Href == "" {
		return nil
	}

	var controllers hpCollection
	if err := c.get(ctx, ss.Links.ArrayControllers.Href, &controllers); err != nil {
		if errors.Is(err, errNotFound) {
			return nil
		}
		return fmt.Errorf("array controllers: %w", err)
	}

	for _, ctrl := range controllers.Members {
		var ac arrayControllerDoc
		if err := c.get(ctx, ctrl.ODataID, &ac); err != nil {
			if errors.Is(err, errNotFound) {
				// This controller's branch, not the walk: the remaining
				// controllers still have drives to report.
				continue
			}
			return fmt.Errorf("array controller %s: %w", ctrl.ODataID, err)
		}
		snap.Inventory.StorageControllers = append(snap.Inventory.StorageControllers, StorageController{
			Location:          ac.Location,
			Model:             ac.Model,
			Firmware:          ac.FirmwareVersion.Current.VersionString,
			Health:            ac.Status.Health,
			BackupPowerStatus: ac.BackupPowerSourceStatus,
			CacheStatus:       ac.cacheStatus(),
		})
		if ac.Links.PhysicalDrives.Href == "" {
			continue
		}

		var drives hpCollection
		if err := c.get(ctx, ac.Links.PhysicalDrives.Href, &drives); err != nil {
			if errors.Is(err, errNotFound) {
				continue
			}
			return fmt.Errorf("physical drives of %s: %w", ctrl.ODataID, err)
		}

		for _, d := range drives.Members {
			var doc diskDriveDoc
			if err := c.get(ctx, d.ODataID, &doc); err != nil {
				if errors.Is(err, errNotFound) {
					// One disk document, one disk lost. The siblings after
					// it are still read.
					continue
				}
				return fmt.Errorf("disk drive %s: %w", d.ODataID, err)
			}
			snap.Inventory.Drives = append(snap.Inventory.Drives, Drive{
				Name:          doc.Location,
				Model:         doc.Model,
				SizeGB:        doc.CapacityGB,
				Protocol:      doc.InterfaceType,
				Health:        doc.Status.Health,
				SerialNumber:  doc.SerialNumber,
				Location:      doc.Location,
				MediaType:     doc.MediaType,
				StatusReasons: doc.DiskDriveStatusReasons,

				Firmware:                doc.FirmwareVersion.Current.VersionString,
				RotationSpeedRPM:        plainInt32(doc.RotationalSpeedRpm),
				LinkSpeedMbps:           plainInt32(doc.InterfaceSpeedMbps),
				TemperatureCelsius:      reported(doc.CurrentTemperatureCelsius),
				PowerOnHours:            reported(doc.PowerOnHours),
				SSDEnduranceUsedPercent: reported(doc.SSDEnduranceUtilizationPercentage),
			})
		}
	}
	return nil
}
