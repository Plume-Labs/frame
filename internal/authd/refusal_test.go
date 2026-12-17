package authd

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/time/rate"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestLogRefusalNamesTheCauseAndNoAccount(t *testing.T) {
	var out bytes.Buffer
	prev, limiter := slog.Default(), refusalLog
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	refusalLog = rate.NewLimiter(0, 4)
	defer func() { slog.SetDefault(prev); refusalLog = limiter }()

	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "frameusers"}, "jane-example-com", errors.New("stale"))
	logRefusal("login: assertion", fmt.Errorf("recording sign count: %w", conflict))
	logRefusal("session: cookie", errBadChallenge)
	logRefusal("session: account lookup", &url.Error{Op: "Get", URL: "https://h/frameusers/jane-example-com", Err: errors.New("connection refused")})
	logRefusal("login: assertion", apierrors.NewInternalError(errors.New("conversion webhook failed")))
	logRefusal("session: cookie", errors.New("over the burst"))

	got := out.String()
	for _, want := range []string{"kubernetes API: Conflict", errBadChallenge.Error(), "Get: connection refused", "conversion webhook failed"} {
		if !strings.Contains(got, want) {
			t.Errorf("log %q does not say %q", got, want)
		}
	}
	for _, not := range []string{"jane", "over the burst"} {
		if strings.Contains(got, not) {
			t.Errorf("log %q should not contain %q", got, not)
		}
	}
}
