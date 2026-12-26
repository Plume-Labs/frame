package authd

import (
	"errors"
	"log/slog"
	"net/url"

	"golang.org/x/time/rate"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// refusalLog bounds the lines an anonymous caller can write by being refused.
var refusalLog = rate.NewLimiter(rate.Limit(1), 10)

// logRefusal says why a sign-in got its bare 401, never naming the FrameUser
// and so the account: an API error is reduced to its reason, a transport error
// loses its URL. InternalError keeps its message, which is where a failing
// conversion webhook says so.
func logRefusal(step string, err error) {
	if !refusalLog.Allow() {
		return
	}
	why := err.Error()
	var transport *url.Error
	switch r := apierrors.ReasonForError(err); {
	case errors.As(err, &transport):
		why = "kubernetes API unreachable: " + transport.Op + ": " + transport.Err.Error()
	case r != metav1.StatusReasonUnknown && r != metav1.StatusReasonInternalError:
		why = "kubernetes API: " + string(r)
	}
	slog.Warn("Sign-in refused", "step", step, "reason", why)
}
