package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// Strata has no Prometheus: its GET /metrics is JSON behind the API key, and its GET
// /health needs none. The manager reads the few fields below and publishes them as
// status.metrics. The key goes to the engine and nowhere else, and no error here carries
// the engine's text or the address: they end up in status.

const (
	strataMetricsBytes   = 1 << 20
	strataMetricsTimeout = 5 * time.Second
	strataGPUNameMax     = 64
	mibBytes             = 1 << 20
	// metricMax and gpuMiBMax are the bounds the CRD puts on what is published.
	metricMax = 1_000_000
	gpuMiBMax = 4_194_304
)

var metricsClient = &http.Client{
	Timeout:       strataMetricsTimeout,
	Transport:     &http.Transport{DisableKeepAlives: true}, // and no proxy
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// strataReading is the part of /metrics that is read. A field the engine leaves out stays nil.
type strataReading struct {
	Live struct {
		Queued   *float64 `json:"queued"`
		Parallel *float64 `json:"parallel"`
		Running  *float64 `json:"running"`
		TokS     *float64 `json:"tok_s"`
	} `json:"live"`
	Hardware struct {
		GPUUtil     *float64 `json:"gpu_util"`
		GPUMemUsed  *float64 `json:"gpu_mem_used"`
		GPUMemTotal *float64 `json:"gpu_mem_total"`
	} `json:"hardware"`
	HardwareStatic struct {
		GPUName string `json:"gpu_name"`
	} `json:"hardware_static"`
}

// readStrata is readStrataAt for a pod's address.
func readStrata(ctx context.Context, ip, apiKey string) (*servicesv1beta1.ServiceMetrics, error) {
	return readStrataAt(ctx, "http://"+net.JoinHostPort(ip, strconv.Itoa(containerPort)), apiKey)
}

// readStrataAt asks /health, then /metrics, at base, and returns the summary.
func readStrataAt(ctx context.Context, base, apiKey string) (*servicesv1beta1.ServiceMetrics, error) {
	// One budget for both requests: a frozen pod must not hold the worker for twice the delay.
	ctx, cancel := context.WithTimeout(ctx, strataMetricsTimeout)
	defer cancel()
	health, err := getJSON(ctx, base+"/health", "", 1<<16)
	if err != nil {
		return nil, fmt.Errorf("reading Strata /health: %w", err)
	}
	var h struct {
		Loaded *bool `json:"loaded"`
	}
	// A body that is no JSON says nothing against an engine that answered 200.
	if json.Unmarshal(health, &h) == nil && h.Loaded != nil && !*h.Loaded {
		return nil, errors.New("the engine says it is not loaded")
	}
	body, err := getJSON(ctx, base+"/metrics", apiKey, strataMetricsBytes)
	if err != nil {
		return nil, fmt.Errorf("reading Strata /metrics: %w", err)
	}
	var r strataReading
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, errors.New("the answer of Strata /metrics is not the JSON expected")
	}
	return &servicesv1beta1.ServiceMetrics{
		ObservedAt:        metav1.Now(),
		GPUName:           cleanName(r.HardwareStatic.GPUName),
		GPUUtilPercent:    whole[int32](r.Hardware.GPUUtil, 100),
		GPUMemoryUsedMiB:  whole[int64](mib(r.Hardware.GPUMemUsed), gpuMiBMax),
		GPUMemoryTotalMiB: whole[int64](mib(r.Hardware.GPUMemTotal), gpuMiBMax),
		Queued:            whole[int32](r.Live.Queued, metricMax),
		Running:           whole[int32](r.Live.Running, metricMax),
		Parallel:          whole[int32](r.Live.Parallel, metricMax),
		TokensPerSecond:   whole[int32](r.Live.TokS, metricMax),
	}, nil
}

// getJSON returns the body of a 200 answer, at most limit bytes. The error says what
// happened and never what was in the answer, the address, or the key.
func getJSON(ctx context.Context, url, apiKey string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("the request could not be made")
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := metricsClient.Do(req)
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return nil, errors.New("no answer in time")
		}
		return nil, errors.New("no answer")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, errors.New("the answer was cut short")
	}
	if int64(len(body)) > limit {
		return nil, errors.New("the answer is too large")
	}
	return body, nil
}

func mib(bytes *float64) *float64 {
	if bytes == nil {
		return nil
	}
	return new(*bytes / mibBytes)
}

// whole rounds v to a number the CRD takes, or nil for an absent or negative one.
func whole[T int32 | int64](v *float64, upper float64) *T {
	if v == nil || math.IsNaN(*v) || *v < 0 {
		return nil
	}
	return new(T(math.Round(min(*v, upper))))
}

// cleanName keeps a card's name printable and short: it is the one text of the engine's
// that is published.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, name)
	if len(name) > strataGPUNameMax {
		name = strings.ToValidUTF8(name[:strataGPUNameMax], "")
	}
	return strings.TrimSpace(name)
}

// Observe is what the controller publishes as status.metrics: Strata's load, read at the
// pod's own address with the instance's key. nil, nil for an engine that has nothing to read.
func (p *Provider) Observe(ctx context.Context, svc *servicesv1beta1.HearthService) (*servicesv1beta1.ServiceMetrics, error) {
	params := provider.Params(svc.Spec.Parameters)
	if params[adoptParam] != "" {
		return nil, nil
	}
	if m, err := p.lookup(params["model"]); err != nil || m.Strata == nil {
		return nil, nil
	}
	apiKey, _, err := p.readAPIKey(ctx, svc)
	if err != nil {
		return nil, err
	}
	ip, err := p.readyPodIP(ctx, svc, map[string]string{"app": svc.Name})
	if err != nil {
		return nil, err
	}
	metrics, err := p.readStrata(ctx, ip, apiKey)
	if err != nil {
		// The reader writes no key; this is a second lock on the same door.
		return nil, errors.New(strings.ReplaceAll(err.Error(), apiKey, "[redacted]"))
	}
	return metrics, nil
}
