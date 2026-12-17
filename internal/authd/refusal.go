package authd

import (
	"log/slog"

	"golang.org/x/time/rate"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// refusalLog bounds the lines an anonymous caller can write by being refused.
var refusalLog = rate.NewLimiter(rate.Limit(1), 10)

// logRefusal says why a sign-in got its bare 401. An API error is reduced to
// its reason: its message names the FrameUser, and so the account.
func logRefusal(step string, err error) {
	if !refusalLog.Allow() {
		return
	}
	why := err.Error()
	if r := apierrors.ReasonForError(err); r != metav1.StatusReasonUnknown {
		why = "kubernetes API: " + string(r)
	}
	slog.Warn("Sign-in refused", "step", step, "reason", why)
}
