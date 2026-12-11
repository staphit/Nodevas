package auth

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// secfixAuthLimitsRewind moves every sign-in budget and resend cooldown d into
// the past, which is what the throttles see when d has gone by. They read
// time.Now() directly, so this is how a test spends an hour without waiting
// one.
func secfixAuthLimitsRewind(sessions *SessionAuth, d time.Duration) {
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	for _, bucket := range sessions.attempts {
		for index := range bucket.at {
			bucket.at[index] = bucket.at[index].Add(-d)
		}
		bucket.touched = bucket.touched.Add(-d)
	}
	for key, last := range sessions.lastOTPRequest {
		sessions.lastOTPRequest[key] = last.Add(-d)
	}
}

// secfixAuthLimitsTrustProxy trusts 10.0.0.0/8 as the reverse proxy for the
// rest of the test.
func secfixAuthLimitsTrustProxy(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { TrustForwardedProto(false) })
	if err := SetTrustedProxyCIDRs([]string{"10.0.0.0/8"}); err != nil {
		t.Fatal(err)
	}
}

// secfixAuthLimitsProxied is a request that reached the hub through the
// trusted proxy at 10.0.0.5, carrying the given X-Forwarded-For lines in
// order, the way a proxy that adds its own line (HAProxy's option
// forwardfor) delivers them: the client's lines first, the proxy's last.
func secfixAuthLimitsProxied(lines ...string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/api/auth/otp/request", nil)
	request.RemoteAddr = "10.0.0.5:443"
	for _, line := range lines {
		request.Header.Add("X-Forwarded-For", line)
	}
	return request
}

// An address that has used up its twelve passcodes for the hour stays out of
// passcodes for the rest of that hour, however long it then keeps quiet. A
// refused request charges nothing, so a sweep on the five-minute sign-in
// window used to drop the hourly budget after a short pause, and the same
// address could have twelve more: about 65 mails an hour instead of 12.
func TestSecfixAuthLimitsHourlyPasscodeBudgetOutlivesAQuietGap(t *testing.T) {
	sessions, _ := otpStoreForTest(t)
	request := httptest.NewRequest(http.MethodPost, "/api/auth/otp/request", nil)
	request.RemoteAddr = "203.0.113.7:4000"

	// One request every 30 seconds stays inside the resend cooldown and the
	// per-minute budgets, so only the hourly one can say no.
	for index := 0; index < otpDailyLimit; index++ {
		secfixAuthLimitsRewind(sessions, otpResendCooldown)
		if _, err := sessions.RequestOTP(request, annEmail); err != nil {
			t.Fatalf("request %d: %v", index+1, err)
		}
	}
	secfixAuthLimitsRewind(sessions, otpResendCooldown)
	if _, err := sessions.RequestOTP(request, annEmail); !errors.Is(err, ErrTooManyOTPRequests) {
		t.Fatalf("13th request in the hour: err = %v, want ErrTooManyOTPRequests", err)
	}

	// Six quiet minutes: past the sign-in window, well inside the hour.
	secfixAuthLimitsRewind(sessions, 6*time.Minute)
	if _, err := sessions.RequestOTP(request, annEmail); !errors.Is(err, ErrTooManyOTPRequests) {
		t.Fatalf("13th request after a 6-minute gap, same hour: err = %v, want ErrTooManyOTPRequests", err)
	}

	// Once the hour has passed the address has its budget back, and the old
	// bucket is not kept forever.
	secfixAuthLimitsRewind(sessions, otpDailyWindow)
	if _, err := sessions.RequestOTP(request, annEmail); err != nil {
		t.Fatalf("request after the hour: %v", err)
	}
	sessions.mu.Lock()
	hourly := sessions.attempts["otp-user-hour:"+emailKey(annEmail)]
	sessions.mu.Unlock()
	if hourly == nil || len(hourly.at) != 1 {
		t.Fatalf("hourly bucket after the hour = %+v, want one fresh entry", hourly)
	}
}

// Step-up passcodes are charged under the same hourly budget, in buckets of
// their own, and the same quiet gap must not reset it.
func TestSecfixAuthLimitsHourlyStepUpBudgetOutlivesAQuietGap(t *testing.T) {
	sessions, _ := otpStoreForTest(t)
	r := signedInRequest(t, sessions)

	for index := 0; index < otpDailyLimit; index++ {
		secfixAuthLimitsRewind(sessions, otpResendCooldown)
		if _, err := sessions.RequestStepUp(r); err != nil {
			t.Fatalf("step-up request %d: %v", index+1, err)
		}
	}
	secfixAuthLimitsRewind(sessions, otpResendCooldown)
	if _, err := sessions.RequestStepUp(r); !errors.Is(err, ErrTooManyOTPRequests) {
		t.Fatalf("13th step-up request in the hour: err = %v, want ErrTooManyOTPRequests", err)
	}
	secfixAuthLimitsRewind(sessions, 6*time.Minute)
	if _, err := sessions.RequestStepUp(r); !errors.Is(err, ErrTooManyOTPRequests) {
		t.Fatalf("13th step-up request after a 6-minute gap, same hour: err = %v, want ErrTooManyOTPRequests", err)
	}
}

// Anyone who knows an address can spend its sign-in passcodes for the hour,
// and the member then cannot sign in again until the oldest is an hour old
// (README, Known limits). What the docs promise alongside that: a member who
// is already signed in stays signed in, and can still step up, because
// step-up passcodes are budgeted apart from sign-in ones.
func TestSecfixAuthLimitsSpentSignInPasscodesLeaveSignedInMemberAlone(t *testing.T) {
	sessions, _ := otpStoreForTest(t)
	member := signedInRequest(t, sessions)
	stranger := httptest.NewRequest(http.MethodPost, "/api/auth/otp/request", nil)
	stranger.RemoteAddr = "198.51.100.23:4000"

	refused := false
	for index := 0; index <= otpDailyLimit && !refused; index++ {
		secfixAuthLimitsRewind(sessions, otpResendCooldown)
		_, err := sessions.RequestOTP(stranger, annEmail)
		refused = errors.Is(err, ErrTooManyOTPRequests)
		if err != nil && !refused {
			t.Fatalf("stranger's request %d: %v", index+1, err)
		}
	}
	if !refused {
		t.Fatal("the stranger never ran out of sign-in passcodes for the address")
	}
	// Past the last mailed passcode's life, inside the hour: no new one.
	secfixAuthLimitsRewind(sessions, OTPTTL+time.Minute)
	other := httptest.NewRequest(http.MethodPost, "/api/auth/otp/request", nil)
	other.RemoteAddr = "192.0.2.40:4000"
	if _, err := sessions.RequestOTP(other, annEmail); !errors.Is(err, ErrTooManyOTPRequests) {
		t.Fatalf("member's own sign-in passcode request inside the hour: err = %v, want ErrTooManyOTPRequests", err)
	}

	if _, err := sessions.Authenticate(member); err != nil {
		t.Fatalf("member's existing session after the stranger's requests: %v", err)
	}
	if _, err := sessions.RequestStepUp(member); err != nil {
		t.Fatalf("member's step-up after the stranger spent the sign-in passcodes: %v", err)
	}
}

// A proxy may add its own X-Forwarded-For line instead of extending the one
// the client sent. The chain is every line in order, so the client's own
// line cannot stand in for the address the proxy saw.
func TestSecfixAuthLimitsClientIPReadsEveryForwardedForLine(t *testing.T) {
	secfixAuthLimitsTrustProxy(t)

	cases := []struct {
		name  string
		lines []string
		want  string
	}{
		{"client line then proxy line", []string{"198.51.100.77", "203.0.113.9"}, "203.0.113.9"},
		{"client claims a trusted proxy", []string{"10.0.0.9", "203.0.113.9"}, "203.0.113.9"},
		{"chain spread over lines", []string{"198.51.100.1", "203.0.113.9, 10.0.0.7"}, "203.0.113.9"},
		{"empty client line", []string{"", "203.0.113.9"}, "203.0.113.9"},
		{"one combined line", []string{"198.51.100.77, 203.0.113.9"}, "203.0.113.9"},
		{"long zone in the client line", []string{"fe80::1%" + strings.Repeat("a", 70), "203.0.113.9"}, "203.0.113.9"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ClientIP(secfixAuthLimitsProxied(testCase.lines...)); got != testCase.want {
				t.Fatalf("ClientIP = %q, want %q", got, testCase.want)
			}
		})
	}
}

// A zone names an interface on the machine that wrote it; it is never part of
// a client's address as the hub sees it, and it is free text of any length.
// A forwarded address with one counts as the proxy's own, like any other
// value the hub cannot use.
func TestSecfixAuthLimitsClientIPRefusesForwardedZones(t *testing.T) {
	secfixAuthLimitsTrustProxy(t)
	for _, value := range []string{"fe80::1%" + strings.Repeat("a", 70), "fe80::1%eth0", "198.51.100.7, fe80::1%x"} {
		if got := ClientIP(secfixAuthLimitsProxied(value)); got != "10.0.0.5" {
			t.Fatalf("ClientIP(X-Forwarded-For: %.40q) = %q, want the proxy's 10.0.0.5", value, got)
		}
	}
}

// A source too long to be an address is still charged. It used to skip the
// per-source budget altogether.
func TestSecfixAuthLimitsOverlongSourceIsStillCharged(t *testing.T) {
	for _, sources := range [][2]string{
		{"fe80::1%" + strings.Repeat("a", 70), "fe80::1%" + strings.Repeat("b", 70)},
		{strings.Repeat("x", 100), strings.Repeat("y", 100)},
	} {
		sessions := NewSessionAuth(&UserStore{})
		for index := 0; index < loginIPLimit; index++ {
			if !sessions.allowLogin(fmt.Sprintf("user%d", index), sources[index%2]) {
				t.Fatalf("attempt %d from an over-long source refused early", index+1)
			}
		}
		if sessions.allowLogin("next", sources[0]) {
			t.Fatalf("over-long source %.20q... skipped the per-source budget", sources[0])
		}
	}
}

// The whole attack through the sign-in door: behind a proxy that adds its own
// line, a client changing its X-Forwarded-For on every request still gets one
// per-source passcode budget.
func TestSecfixAuthLimitsForgedForwardedLineDoesNotBuyAFreshBudget(t *testing.T) {
	secfixAuthLimitsTrustProxy(t)
	sessions, _ := otpStoreForTest(t)
	for index := 0; index < otpRequestLimit; index++ {
		request := secfixAuthLimitsProxied(fmt.Sprintf("198.51.100.%d", index+1), "203.0.113.9")
		if _, err := sessions.RequestOTP(request, fmt.Sprintf("nobody%d@example.test", index)); !errors.Is(err, ErrNoSuchAccount) {
			t.Fatalf("request %d: err = %v, want ErrNoSuchAccount", index+1, err)
		}
	}
	request := secfixAuthLimitsProxied("198.51.100.200", "203.0.113.9")
	if _, err := sessions.RequestOTP(request, "nobody-else@example.test"); !errors.Is(err, ErrTooManyOTPRequests) {
		t.Fatalf("request with a fresh forged line: err = %v, want ErrTooManyOTPRequests", err)
	}
}
