package profiles

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/StuHelper/stuhelper-platform/policy"
)

const (
	PolicyAccountClosureCoolingDays = "profiles.account_closure_cooling_days"

	defaultAccountClosureCoolingDays = 7
	minAccountClosureCoolingDays     = 1
	maxAccountClosureCoolingDays     = 30
)

// PolicyDescriptors returns the dynamic configuration descriptors owned by profiles.
func PolicyDescriptors() []policy.Descriptor {
	minDays := int64(minAccountClosureCoolingDays)
	maxDays := int64(maxAccountClosureCoolingDays)
	return []policy.Descriptor{
		{
			Key:            PolicyAccountClosureCoolingDays,
			Module:         "profiles",
			Scope:          policy.Global,
			ValueType:      policy.Int,
			Unit:           "days",
			Default:        json.RawMessage(strconv.Itoa(defaultAccountClosureCoolingDays)),
			Min:            &minDays,
			Max:            &maxDays,
			TitleKey:       "policy.profiles.account_closure_cooling_days.title",
			DescriptionKey: "policy.profiles.account_closure_cooling_days.description",
		},
	}
}

type closureCoolingContextKey struct{}
type closureCoolingErrContextKey struct{}

// WithClosureCoolingDuration attaches the resolved account closure cooling period
// to the repository transaction context.
func WithClosureCoolingDuration(ctx context.Context, d time.Duration) context.Context {
	if d <= 0 {
		return ctx
	}
	return context.WithValue(ctx, closureCoolingContextKey{}, d)
}

// WithClosureCoolingError records a deferred policy-store error so idempotent
// replays of already-committed closures or snapshotted intents still succeed
// while newly created closure requests fail closed.
func WithClosureCoolingError(ctx context.Context, err error) context.Context {
	if err == nil {
		return ctx
	}
	return context.WithValue(ctx, closureCoolingErrContextKey{}, err)
}

// ClosureCoolingErrorFor returns any deferred cooling-policy error on ctx.
func ClosureCoolingErrorFor(ctx context.Context) error {
	if ctx != nil {
		if err, ok := ctx.Value(closureCoolingErrContextKey{}).(error); ok {
			return err
		}
	}
	return nil
}

// ClosureCoolingDurationFor returns the context-resolved closure cooling duration
// or the baseline 7-day default.
func ClosureCoolingDurationFor(ctx context.Context) time.Duration {
	if ctx != nil {
		if d, ok := ctx.Value(closureCoolingContextKey{}).(time.Duration); ok && d > 0 {
			return d
		}
	}
	return time.Duration(defaultAccountClosureCoolingDays) * 24 * time.Hour
}

// ClosureCoolingDuration resolves the active account closure cooling period.
func (s *Service) ClosureCoolingDuration(ctx context.Context) (time.Duration, error) {
	if s == nil || s.Policies == nil {
		return time.Duration(defaultAccountClosureCoolingDays) * 24 * time.Hour, nil
	}
	days, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyAccountClosureCoolingDays}).Get(ctx, "")
	if err != nil || days < minAccountClosureCoolingDays || days > maxAccountClosureCoolingDays {
		return 0, ErrUnavailable
	}
	return time.Duration(days) * 24 * time.Hour, nil
}
