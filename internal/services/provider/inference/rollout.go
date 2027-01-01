package inference

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// New settings are on trial until the server answers. If it does not, the last ones
// that did are put back: once, because the failed ones are remembered and not tried
// again until someone approves them. All of it is in status, which a restart of the
// manager keeps and only the manager may write: an annotation would let whoever may
// edit a HearthService choose the image and arguments to "put back".

const (
	startMinutesParam   = "startMinutes"
	defaultStartMinutes = 30
	// slowestDownload is the MiB per second a download is given time for.
	slowestDownload = 2
	// blockedGrace is how long a pod may look stuck, from when it does: a crash may
	// be a download that will go through next time.
	blockedGrace = 2 * time.Minute
	trialRequeue = 15 * time.Second
	trialTimeout = 30 * time.Second
	maxServed    = 16
	// maxFailure keeps a failure readable in status.
	maxFailure = 1024

	reasonTrying     = "Trying"
	reasonRolledBack = "RolledBack"
	reasonStopped    = "Stopped"
)

type settings = servicesv1beta1.RolloutSettings

// newSettings are what svc's parameters rendered to.
func newSettings(svc *servicesv1beta1.HearthService, image string, args []string, sizing provider.Sizing) settings {
	params := provider.Params(svc.Spec.Parameters)
	delete(params, acceptChangesParam)
	return settings{Image: image, Args: args, CPU: sizing.CPU, Memory: sizing.Memory, Parameters: params}
}

// fingerprint names settings on one object. Another object of the same name is not
// the one they were tried on.
func fingerprint(uid types.UID, s *settings) string {
	fp := shortHash("%q %q %q %q %q", uid, s.Image, s.Args, s.CPU, s.Memory)
	if len(s.Env) > 0 {
		fp = shortHash("%q %q %q %q %q", uid, s.Image, s.CPU, s.Memory, s.Env)
	}
	// Only when set: the fingerprints stored before it existed must not move.
	if request := s.Parameters[cpuRequestParam]; request != "" {
		return shortHash("%q %q", fp, request)
	}
	return fp
}

func shortHash(format string, a ...any) string {
	sum := sha256.Sum256(fmt.Appendf(nil, format, a...))
	return hex.EncodeToString(sum[:8])
}

func rolloutOf(svc *servicesv1beta1.HearthService) *servicesv1beta1.Rollout {
	if svc.Status.Rollout == nil {
		svc.Status.Rollout = &servicesv1beta1.Rollout{}
	}
	return svc.Status.Rollout
}

func tried(a *servicesv1beta1.RolloutAttempt, fp string) bool { return a != nil && a.Settings == fp }

// begin puts settings on trial. It is stored before anything is written, so that a
// manager that stops in between knows there is something to undo. With nothing to go
// back to there is nothing to lose, and the end of the pass stores it.
func (p *Provider) begin(ctx context.Context, svc *servicesv1beta1.HearthService, fp string) error {
	ro := rolloutOf(svc)
	ro.Trying = &servicesv1beta1.RolloutAttempt{Settings: fp, Since: metav1.Now()}
	ro.Failed, ro.Pending = nil, nil
	return p.store(ctx, svc)
}

func (p *Provider) store(ctx context.Context, svc *servicesv1beta1.HearthService) error {
	if svc.Status.Rollout.LastGood == nil {
		return nil
	}
	if err := p.client.Status().Update(ctx, svc); err != nil {
		return fmt.Errorf("recording the rollout of %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	return nil
}

// choose says which settings an instance of our own runs: those it asks for, or the
// last good ones if those already failed.
func (p *Provider) choose(ctx context.Context, svc *servicesv1beta1.HearthService, want settings) (settings, error) {
	ro, fp := rolloutOf(svc), fingerprint(svc.UID, &want)
	if ro.LastGood != nil && fingerprint(svc.UID, ro.LastGood) == fp {
		ro.LastGood, ro.Trying, ro.Failed, ro.Pending = &want, nil, nil, nil
		return want, nil
	}
	placed := string(svc.Spec.Parameters[placementParam]) != ""
	if tried(ro.Failed, fp) && (ro.LastGood != nil || placed) {
		code := shortHash("%q %d", fp, ro.Failed.Since.Unix())
		if string(svc.Spec.Parameters[acceptChangesParam]) != code {
			if ro.LastGood == nil {
				ro.Pending = &servicesv1beta1.RolloutPending{Code: code}
				return want, nil
			}
			ro.Failed.Restored = true
			ro.Pending = &servicesv1beta1.RolloutPending{Code: code, Changes: changesBetween(ro.LastGood, &want)}
			return *ro.LastGood, nil
		}
		return want, p.begin(ctx, svc, fp)
	}
	if !tried(ro.Trying, fp) {
		return want, p.begin(ctx, svc, fp)
	}
	return want, nil
}

func changesBetween(from, to *settings) []string {
	out := slices.Sorted(maps.Values(diffArgs(from.Args, to.Args)))
	differ := func(name, from, to string) {
		if from != to {
			out = append(out, fmt.Sprintf("%s: %s, the model says %s", name, from, to))
		}
	}
	differ("image", from.Image, to.Image)
	differ("cpu", from.CPU, to.CPU)
	if from.Parameters[cpuRequestParam] != to.Parameters[cpuRequestParam] {
		differ("cpu request", cmp.Or(from.Parameters[cpuRequestParam], "default"), cmp.Or(to.Parameters[cpuRequestParam], "default"))
	}
	differ("memory", from.Memory, to.Memory)
	for _, name := range slices.Sorted(maps.Keys(to.Env)) {
		differ(name, from.Env[name], to.Env[name])
	}
	return out
}

// judge closes a trial, one way or the other, from what the Deployment does.
func (p *Provider) judge(
	ctx context.Context, svc *servicesv1beta1.HearthService, fp string, want settings, rolledBack bool,
	labels map[string]string, apiKey string, result provider.Result,
) (provider.Result, error) {
	ro := rolloutOf(svc)
	if rolledBack {
		result.Message = fmt.Sprintf("%s. The new settings did not work (%s) and the last ones that did are back",
			result.Message, ro.Failed.Message)
		if ro.Pending != nil {
			result.Message += fmt.Sprintf("; to try them again, set parameters.acceptChanges to %q", ro.Pending.Code)
		}
		if result.Ready {
			result.Reason = reasonRolledBack
		} else {
			result.RequeueAfter = trialRequeue
		}
		return result, nil
	}
	if !tried(ro.Trying, fp) {
		return result, nil
	}

	failure := fmt.Sprintf("%s: %s", result.Reason, result.Message)
	blocked := result.Reason == corev1.PodReasonUnschedulable || blockedWaitingReasons[result.Reason]
	var unreachable *provider.Result
	if result.Ready {
		ask := p.ask
		if len(want.Env) > 0 {
			ask = p.askStrata
		}
		err := p.trial(ctx, svc, labels, apiKey, p.askAs(svc, ask))
		if err == nil {
			p.succeed(svc, want)
			return result, nil
		}
		failure = err.Error()
		if errors.Is(err, errUnreachable) {
			unreachable = new(result)
			unreachable.Message += "; " + failure
		}
		if ro.LastGood != nil {
			// Not for an instance that never answered a trial: the manager may
			// have no way to its pods, and it was Ready without one before.
			result.Ready, result.Reason = false, reasonTrying
			result.Message = "started, and has not answered yet: " + failure
		}
	}
	switch {
	case !blocked:
		ro.Trying.BlockedSince = nil
	case ro.Trying.BlockedSince == nil:
		ro.Trying.BlockedSince = new(metav1.Now())
	}
	age := time.Since(p.watchedFrom(svc, ro.Trying))
	if age < p.startLimit(svc) && (!blocked || time.Since(ro.Trying.BlockedSince.Time) < blockedGrace) {
		result.RequeueAfter = trialRequeue
		return result, nil
	}
	if unreachable != nil {
		return *unreachable, nil
	}
	// Ready, and not answering the manager, is not proof enough to stop it.
	if ro.LastGood == nil && (result.Ready || svc.Spec.Parameters[placementParam] == "") {
		return result, nil
	}
	if len(failure) > maxFailure {
		failure = strings.ToValidUTF8(failure[:maxFailure], "") + "…"
	}
	ro.Failed = &servicesv1beta1.RolloutAttempt{Settings: fp, Since: metav1.Now(), Message: failure}
	ro.Trying = nil
	if err := p.store(ctx, svc); err != nil {
		return provider.Result{}, err
	}
	if ro.LastGood == nil {
		return provider.Result{
			Reason: provider.ReasonRollingBack, Message: "the model did not start, stopping it: " + failure,
			Provisioned: result.Provisioned, RequeueAfter: time.Second,
		}, nil
	}
	return provider.Result{
		Reason:       provider.ReasonRollingBack,
		Message:      "the new settings did not work, putting the last ones that did back: " + failure,
		Provisioned:  result.Provisioned,
		RequeueAfter: time.Second,
	}, nil
}

// succeed records settings that answered.
func (p *Provider) succeed(svc *servicesv1beta1.HearthService, good settings) {
	ro := rolloutOf(svc)
	ro.LastGood, ro.Trying, ro.Failed, ro.Pending = &good, nil, nil, nil
	if name := good.Parameters["model"]; name != "" && !slices.Contains(ro.Served, name) {
		ro.Served = append(ro.Served, name)
		ro.Served = ro.Served[max(0, len(ro.Served)-maxServed):]
	}
}

// startLimit is how long new settings may take: parameters.startMinutes, or what loading
// takes, after the download of a model that has not served here yet.
func (p *Provider) startLimit(svc *servicesv1beta1.HearthService) time.Duration {
	params := provider.Params(svc.Spec.Parameters)
	if minutes, err := strconv.Atoi(params[startMinutesParam]); err == nil && minutes > 0 {
		return time.Duration(minutes) * time.Minute
	}
	limit := defaultStartMinutes * time.Minute
	m, err := p.lookup(params["model"])
	if err == nil && m.Strata != nil {
		return strataStartMinutes * time.Minute
	}
	if err == nil && m.HFRepo != "" && m.HFRevision == "" && !slices.Contains(rolloutOf(svc).Served, params["model"]) {
		limit += time.Duration(diskMiB(m)/slowestDownload) * time.Second
	}
	return limit
}

// watch is the trial this manager follows for an instance, and since when.
type watch struct {
	settings string
	since    time.Time
}

// watchedFrom is when the trial's clock starts: not while no manager was there to see
// the server start.
func (p *Provider) watchedFrom(svc *servicesv1beta1.HearthService, a *servicesv1beta1.RolloutAttempt) time.Time {
	seen, ok := p.watches.Load(svc.UID)
	w, _ := seen.(watch)
	if !ok || w.settings != a.Settings {
		w = watch{a.Settings, time.Now()}
		p.watches.Store(svc.UID, w)
	}
	if w.since.After(a.Since.Time) {
		return w.since
	}
	return a.Since.Time
}

// trial asks a ready pod for one token. A pod's own address, not the Service's: that
// one could lead out of the cluster, and to a pod of the old settings.
func (p *Provider) trial(
	ctx context.Context, svc *servicesv1beta1.HearthService, labels map[string]string, apiKey string,
	ask func(ctx context.Context, ip, apiKey string) error,
) error {
	ip, err := p.readyPodIP(ctx, svc, labels)
	if err != nil {
		return err
	}
	err = ask(ctx, ip, apiKey)
	if errors.Is(err, errBusy) {
		return nil
	}
	return err
}

// readyPodIP is the address of a ready pod of the instance.
func (p *Provider) readyPodIP(ctx context.Context, svc *servicesv1beta1.HearthService, labels map[string]string) (string, error) {
	var pods corev1.PodList
	if err := p.client.List(ctx, &pods, client.InNamespace(svc.Namespace), client.MatchingLabels(labels)); err != nil {
		return "", fmt.Errorf("%w: listing pods: %w", errUnreachable, err)
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp == nil && pod.Status.PodIP != "" && slices.ContainsFunc(pod.Status.Conditions,
			func(c corev1.PodCondition) bool { return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue }) {
			return pod.Status.PodIP, nil
		}
	}
	return "", fmt.Errorf("%w: no ready pod", errUnreachable)
}

var (
	// errUnreachable says nothing of the server: the manager has no way to it.
	errUnreachable = errors.New("the manager cannot reach the server to check it")
	// errBusy is a server that took the question and has not got to it: it serves others.
	errBusy = errors.New("the server is busy")
)

var trialClient = &http.Client{
	Timeout:       trialTimeout,
	Transport:     &http.Transport{DisableKeepAlives: true}, // and no proxy
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// askAs is ask, or the question a decision model answers when the instance serves one.
func (p *Provider) askAs(svc *servicesv1beta1.HearthService, ask func(context.Context, string, string) error) func(context.Context, string, string) error {
	if m, err := p.lookup(provider.Params(svc.Spec.Parameters)["model"]); err == nil && m.Decision {
		return p.askDecision
	}
	return ask
}

// askServer has llama.cpp complete one token.
func askServer(ctx context.Context, ip, apiKey string) error {
	return ask(ctx, ip, apiKey, "/completion", `{"prompt":"Hello","n_predict":1}`)
}

func ask(ctx context.Context, ip, apiKey, path, body string) error {
	url := "http://" + net.JoinHostPort(ip, strconv.Itoa(containerPort)) + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	connected := false
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected = true },
	}))
	resp, err := trialClient.Do(req)
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	}
	var timeout net.Error
	switch {
	case err == nil:
	case !connected:
		return fmt.Errorf("%w: %w", errUnreachable, err)
	case errors.As(err, &timeout) && timeout.Timeout():
		return errBusy
	default:
		return err
	}
	if resp.StatusCode != http.StatusOK {
		// The body is the server's to write, and status is shown.
		return fmt.Errorf("a one-token request was answered %d", resp.StatusCode)
	}
	return nil
}
