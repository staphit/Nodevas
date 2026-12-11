package auth

import (
	"context"
	"log/slog"
	"net/http"
	"nodevas/internal/identity"
	"nodevas/internal/logging"
	"strings"
	"sync"
	"time"

	"nodevas/internal/locale"
)

const (
	SessionCookieName = "nodevas_session"
	SessionTTL        = 12 * time.Hour
	// A browser tab left open all day should not be logged out mid-edit, so a
	// Session that is still being used is extended.
	sessionRenewAfter = 1 * time.Hour

	// MaxLoginBodyBytes is the recommended login-handler body cap. The auth
	// layer independently validates each decoded field as a second boundary.
	MaxLoginBodyBytes = 8 << 10

	loginUserWindow   = 5 * time.Minute
	LoginFailureLimit = 10 // retained name for compatibility; all attempts count
	loginIPWindow     = 1 * time.Minute
	loginIPLimit      = 20
	maxLoginBuckets   = 2048
	maxSessions       = 4096
)

type Session struct {
	actor    identity.Actor
	revision string
	created  time.Time
	expires  time.Time
	// steppedUp is when this session last completed a step-up (zero: never).
	// See stepup.go.
	steppedUp time.Time
	// expiryLogged is set once a request has presented the session after it
	// expired, so that is logged once (see logSessionExpired).
	expiryLogged bool
}

type loginBucket struct {
	at      []time.Time
	touched time.Time
	// window is the longest window the bucket has been charged under. The
	// sweep keeps the bucket for that long after its last charge, so an
	// hourly budget is not forgotten after a few quiet minutes.
	window time.Duration
}

// SessionAuth is the authenticator for a server other machines can reach:
// accounts, Session cookies, and CSRF tokens.
//
// Sessions are answered from memory and mirrored into the workspace database,
// so a restart no longer signs everybody out. That used to be the deliberately
// safe direction — no session file could outlive a removed account — and the
// guarantee is now kept by Authenticate instead: every request re-reads the
// account's revision, and a session whose account has changed or gone is
// refused on the spot. Its map entry is removed only after the database delete
// commits; on failure it remains refused and the deletion is retried by later
// checks. Persisting a token buys nobody anything the account itself no longer
// authorises. The map and the table are keyed by the token's sha256, never by
// the token; see sessionKey.
type SessionAuth struct {
	users *UserStore
	store sessionStore

	mu       sync.Mutex
	sessions map[string]*Session
	attempts map[string]*loginBucket
	// One live passcode per account, keyed by account ID. See otp.go.
	otps map[string]*pendingOTP
	// The last request time is kept separately from the pending code so that
	// consuming or expiring a code cannot bypass the resend cooldown.
	lastOTPRequest map[string]time.Time
	// maxActiveUsers caps how many distinct accounts may hold a session at
	// once; zero means no cap. See SetMaxActiveUsers.
	maxActiveUsers int

	// Step-up (stepup.go): one live passcode per session, keyed by session
	// key; how long a step-up lasts; and the clock step-ups are judged by,
	// which tests replace.
	stepUps      map[string]*pendingOTP
	stepUpWindow time.Duration
	now          func() time.Time

	// Two-factor sign-in (totp_session.go): pending sign-ins keyed by the
	// ticket's digest, and recent wrong authenticator codes per account.
	pendingSignIns map[string]*pendingSignIn
	totpFailures   map[string][]time.Time
}

func NewSessionAuth(users *UserStore) *SessionAuth {
	store := sessionStore{}
	if users != nil {
		store.database = users.database
	}
	return &SessionAuth{
		users:          users,
		store:          store,
		sessions:       store.load(time.Now()),
		attempts:       map[string]*loginBucket{},
		otps:           map[string]*pendingOTP{},
		lastOTPRequest: map[string]time.Time{},
		stepUps:        map[string]*pendingOTP{},
		stepUpWindow:   DefaultStepUpWindow,
		now:            time.Now,
		pendingSignIns: map[string]*pendingSignIn{},
		totpFailures:   map[string][]time.Time{},
	}
}

// ErrTooManyActiveUsers is returned when the operator's seat limit is already
// taken by other people. It is deliberately distinguishable from bad
// credentials: the person got the passcode right, and telling them the server
// is full is not a fact an attacker did not already have.
var ErrTooManyActiveUsers = locale.Errorf("the maximum number of people are already signed in; ask one of them to sign out", "已登入的人數已達上限；請其中一人登出")

// ErrSessionPersistence means a destructive session transaction did not
// commit. Callers can distinguish infrastructure failure from rejected
// credentials without exposing the database error to a remote client.
var ErrSessionPersistence = locale.Errorf("session persistence is unavailable", "無法保存工作階段")

// SetMaxActiveUsers caps how many distinct accounts may be signed in at once.
// Zero, the default, means no cap.
//
// The unit is accounts rather than sessions on purpose: one person with a
// phone and a laptop is one person, and a limit that counted tabs would lock
// them out of their own second device. A login beyond the cap is refused
// rather than allowed to evict somebody — evicting would let anyone who
// reaches the login form push the people already working off the server.
func (a *SessionAuth) SetMaxActiveUsers(limit int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if limit < 0 {
		limit = 0
	}
	a.maxActiveUsers = limit
}

// ActiveUsers reports how many distinct accounts hold a live session.
func (a *SessionAuth) ActiveUsers() int {
	now := time.Now()
	a.mu.Lock()
	// A persistence failure leaves the expired entries in the map so the
	// process and a restart cannot disagree. They still are not live users.
	_ = a.sweepSessionsLocked(now)
	count := len(a.activeUserIDsLocked(now))
	a.mu.Unlock()
	return count
}

// MaxActiveUsers is the seat limit SetMaxActiveUsers set; zero means none.
func (a *SessionAuth) MaxActiveUsers() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.maxActiveUsers
}

// seatAvailableLocked reports whether this account may open a session under
// the seat limit. Somebody already signed in on another device is always
// allowed: the limit counts people, and their phone is not a second person.
func (a *SessionAuth) seatAvailableLocked(userID string, now time.Time) bool {
	if a.maxActiveUsers <= 0 {
		return true
	}
	active := a.activeUserIDsLocked(now)
	if _, alreadyHere := active[userID]; alreadyHere {
		return true
	}
	return len(active) < a.maxActiveUsers
}

func (a *SessionAuth) activeUserIDsLocked(now time.Time) map[string]struct{} {
	ids := make(map[string]struct{}, len(a.sessions))
	for _, session := range a.sessions {
		if now.After(session.expires) {
			continue
		}
		ids[session.actor.ID] = struct{}{}
	}
	return ids
}

func (a *SessionAuth) NeedsCSRF() bool { return true }
func (a *SessionAuth) Remote() bool    { return true }

// CurrentActor returns live account authority, not a session snapshot.
func (a *SessionAuth) CurrentActor(ctx context.Context, id string) (identity.Actor, string, bool) {
	return a.users.ActorRevision(ctx, id)
}

// LookupActor is CurrentActor for work done on an account's behalf outside
// any request: it tells an account that is gone (not found) from one that
// could not be read (an error), which the caller may try again.
func (a *SessionAuth) LookupActor(ctx context.Context, id string) (identity.Actor, bool, error) {
	user, found, err := a.users.lookupAccount(ctx, id)
	if err != nil || !found {
		return identity.Actor{}, false, err
	}
	return identity.Actor{ID: user.ID, Name: user.Name, Role: user.Role}, true, nil
}

// Authenticate resolves the session cookie to an account. The
// X-Nodevas-Agent-Role header is deliberately ignored here: it is only
// trustworthy on a loopback server, where the OS account is the boundary. The
// MCP sidecar refuses to talk to non-loopback servers, so no legitimate agent
// request ever reaches a session-authenticated deployment with that header.
func (a *SessionAuth) Authenticate(r *http.Request) (identity.Actor, error) {
	actor, _, err := a.AuthenticateWithEmail(r)
	return actor, err
}

// AuthenticateWithEmail is Authenticate, and the account's sign-in address as
// well: the check reads the account's row on every request anyway, and the
// request's log line names the address.
func (a *SessionAuth) AuthenticateWithEmail(r *http.Request) (identity.Actor, string, error) {
	token, ok := SessionToken(r)
	if !ok {
		return identity.Actor{}, "", ErrUnauthenticated
	}
	key := sessionKey(token)
	a.mu.Lock()
	found, ok := a.sessions[key]
	if !ok {
		a.mu.Unlock()
		return identity.Actor{}, "", ErrUnauthenticated
	}
	now := time.Now()
	if now.After(found.expires) {
		first := !found.expiryLogged
		found.expiryLogged = true
		_ = a.removeSessionsLocked(key)
		a.mu.Unlock()
		if first {
			logSessionExpired(r, found.actor)
		}
		return identity.Actor{}, "", ErrUnauthenticated
	}
	actor := found.actor
	revision := found.revision
	a.mu.Unlock()

	// The request's context, so a client that disconnects mid-request releases
	// the read slot this query is holding instead of pinning it until the
	// query gives up on its own. A cancelled read reads as "no such revision" and
	// the request is refused, which is the direction an authentication check
	// must fail in anyway.
	currentRevision, email, exists := a.users.revisionAndEmail(r.Context(), actor.ID)
	if !exists || currentRevision != revision {
		a.mu.Lock()
		if a.sessions[key] == found {
			_ = a.removeSessionsLocked(key)
		}
		a.mu.Unlock()
		return identity.Actor{}, "", ErrUnauthenticated
	}

	a.renew(key, found, now)
	return actor, email, nil
}

// logSessionExpired writes the process-log line for an expired session that a
// request presented. It is a log line rather than an audit row: the trail
// records what people did, and a session running out is nobody's act. The
// refusal forgets the session, and one whose delete did not commit stays in
// the map, refused, until a later check retries it, marked as logged: either
// way one session makes one line.
func logSessionExpired(r *http.Request, actor identity.Actor) {
	slog.Default().LogAttrs(r.Context(), slog.LevelInfo, "auth.session.expired failure",
		logging.Event(logging.CategoryAuthentication, "auth.session.expired", logging.OutcomeFailure),
		logging.User(actor.ID, actor.Name),
		logging.ClientIP(ClientIP(r)),
		logging.Request(r.Context()),
	)
}

// renew pushes a session's expiry out, but only once it is old enough to be
// worth a write: a busy tab would otherwise touch the database on every
// request for a deadline that moves by an hour.
func (a *SessionAuth) renew(key string, session *Session, now time.Time) {
	a.mu.Lock()
	stale := a.sessions[key] == session &&
		time.Until(session.expires) < SessionTTL-sessionRenewAfter
	if stale {
		session.expires = now.Add(SessionTTL)
	}
	expires := session.expires
	a.mu.Unlock()
	if stale {
		a.store.touch(key, expires)
	}
}

// Login verifies credentials and opens a Session. The returned CSRF token is
// what the browser echoes back in the X-CSRF-Token header.
//
// The context is a parameter rather than r.Context() because there is no
// request here: this is the entry point for an embedder or a test that has
// credentials but no HTTP in front of them. Handlers want LoginRequest.
func (a *SessionAuth) Login(ctx context.Context, name, password string) (identity.Actor, string, string, error) {
	return a.login(ctx, name, password, "")
}

// LoginRequest applies source-IP limiting using only forwarding headers from
// configured trusted proxies. HTTP handlers should prefer it over Login.
func (a *SessionAuth) LoginRequest(r *http.Request, name, password string) (identity.Actor, string, string, error) {
	return a.login(requestContext(r), name, password, ClientIP(r))
}

func (a *SessionAuth) login(ctx context.Context, name, password, source string) (identity.Actor, string, string, error) {
	name = strings.TrimSpace(name)
	if !a.allowLogin(name, source) {
		return identity.Actor{}, "", "", ErrTooManyLogins
	}
	if !validLoginInput(name, password) {
		return identity.Actor{}, "", "", ErrBadCredentials
	}
	actor, revision, ok := a.users.VerifyWithRevision(ctx, name, password)
	if !ok {
		// VerifyWithRevision cannot say why it said no, so ask the context.
		// Someone whose browser went away did not offer a wrong password, and
		// reporting it as one would write a sign-in failure into the audit
		// trail that nobody attempted. The throttle was already charged before
		// the hash ran and is not refunded here — that ordering is what keeps a
		// caller from spending the server's Argon2 budget for free, and undoing
		// it for cancelled requests would hand back exactly that.
		if err := contextFailure(ctx); err != nil {
			return identity.Actor{}, "", "", err
		}
		return identity.Actor{}, "", "", ErrBadCredentials
	}
	return a.openSession(actor, revision)
}

// requestContext is the request's context, or a background one when there is
// no request. Both OTP entry points accept a nil *http.Request, and a nil
// receiver would panic on r.Context() before any of the throttles ran.
func requestContext(r *http.Request) context.Context {
	if r == nil {
		return context.Background()
	}
	return r.Context()
}

// contextFailure reports the context's error, if any. It exists so the sign-in
// paths all phrase the same question the same way: "was this a refusal, or did
// the caller stop waiting?"
func contextFailure(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// openSession mints the cookie pair and records the session. Every sign-in
// path ends in openSessionLocked, so the seat limit and the eviction rules
// cannot drift apart between them.
func (a *SessionAuth) openSession(actor identity.Actor, revision string) (identity.Actor, string, string, error) {
	token, csrf, err := newSessionTokens()
	if err != nil {
		return identity.Actor{}, "", "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.openSessionLocked(actor, revision, token, time.Now()); err != nil {
		return identity.Actor{}, "", "", err
	}
	return actor, token, csrf, nil
}

// newSessionTokens draws the session cookie and its CSRF partner. Drawn before
// the lock is taken: crypto/rand can block, and nothing about the tokens
// depends on the state the lock protects.
func newSessionTokens() (token, csrf string, err error) {
	if token, err = RandomToken(); err != nil {
		return "", "", err
	}
	if csrf, err = RandomToken(); err != nil {
		return "", "", err
	}
	return token, csrf, nil
}

// openSessionLocked records a session for token. It must be called with a.mu
// held, which is what lets LoginWithOTP revoke an account's other sessions and
// open the new one without another sign-in landing in between.
func (a *SessionAuth) openSessionLocked(actor identity.Actor, revision, token string, now time.Time) error {
	if err := a.sweepSessionsLocked(now); err != nil {
		return err
	}
	if !a.seatAvailableLocked(actor.ID, now) {
		return ErrTooManyActiveUsers
	}
	for len(a.sessions) >= maxSessions {
		if err := a.evictOldestSessionLocked(); err != nil {
			return err
		}
	}
	key := sessionKey(token)
	session := &Session{
		actor: actor, revision: revision, created: now, expires: now.Add(SessionTTL),
	}
	a.sessions[key] = session
	// Creation shares the same ordering lock as every destructive transaction.
	// If save ran after unlocking, a concurrent account revoke could commit its
	// DELETE before this INSERT and the delayed row would resurrect on restart.
	a.store.save(key, session)
	return nil
}

// Logout removes persistence before the in-memory session. An error therefore
// has one meaning: the session remains live in both places and the caller may
// retry without a restart unexpectedly bringing it back.
func (a *SessionAuth) Logout(token string) error {
	key := sessionKey(token)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.removeSessionsLocked(key)
}

// allowLogin atomically charges the source and account buckets before Argon2
// starts. Rotating names cannot bypass the source budget, and every map and
// timestamp slice is bounded.
func (a *SessionAuth) allowLogin(name, source string) bool {
	account := ""
	if userNamePattern.MatchString(name) {
		account = "user:" + strings.ToLower(name)
	}
	return a.chargeLogin(account, source)
}

// allowEmailLogin is allowLogin for the email sign-in: the address, already
// reduced to its throttle key, stands where the account name does. An empty
// key charges only the per-source budget.
func (a *SessionAuth) allowEmailLogin(key, source string) bool {
	account := ""
	if key != "" {
		account = "email:" + key
	}
	return a.chargeLogin(account, source)
}

// chargeLogin charges the per-source sign-in budget, plus the per-account one
// when account is not empty.
//
// There is deliberately no hub-wide budget. Every attempt would count against
// it, so a stranger spending a request a second from a few addresses would
// hold the door shut for everybody; the per-source, per-address and
// per-passcode budgets already bound guessing, and the pre-auth limiter bounds
// the load.
func (a *SessionAuth) chargeLogin(account, source string) bool {
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sweepAttemptsLocked(now)

	var charges []rateCharge
	if source = normalizeSource(source); source != "" {
		charges = append(charges, rateCharge{key: "ip:" + source, window: loginIPWindow, limit: loginIPLimit})
	}
	if account != "" {
		charges = append(charges, rateCharge{key: account, window: loginUserWindow, limit: LoginFailureLimit})
	}
	return a.chargeLocked(charges, now)
}

// chargeAccount charges only an account's own budget, for a check a signed-in
// person makes (step-up, authenticator changes). Strangers cannot reach it, so
// nothing they send to the sign-in door counts against it.
func (a *SessionAuth) chargeAccount(account string) bool {
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sweepAttemptsLocked(now)
	return a.chargeLocked([]rateCharge{{key: account, window: loginUserWindow, limit: LoginFailureLimit}}, now)
}

// rateCharge is one budget: how many events of a kind are allowed in a window.
type rateCharge struct {
	key    string
	window time.Duration
	limit  int
}

// chargeLocked is all-or-nothing: every budget is checked before any is spent,
// so a request that is going to be refused does not consume the budget of the
// requests that come after it.
func (a *SessionAuth) chargeLocked(charges []rateCharge, now time.Time) bool {
	for _, item := range charges {
		if len(a.recentAttemptsLocked(item.key, item.window, now)) >= item.limit {
			return false
		}
	}
	for _, item := range charges {
		bucket := a.attempts[item.key]
		if bucket == nil {
			a.makeBucketRoomLocked()
			bucket = &loginBucket{}
			a.attempts[item.key] = bucket
		}
		bucket.at = append(bucket.at, now)
		bucket.touched = now
		if item.window > bucket.window {
			bucket.window = item.window
		}
	}
	return true
}

// overlongSource is the one bucket every source too long to be an address
// shares.
const overlongSource = "overlong"

// normalizeSource is the per-source bucket key, and "" only for no source at
// all (a caller with no request, such as Login). A source that is still too
// long once keyed is not an address anybody connects from; it shares one
// bucket rather than skipping the per-source budget, so no value a client
// can get here buys a way around it.
func normalizeSource(source string) string {
	source = strings.TrimSpace(source)
	if source == "" {
		return ""
	}
	// SourceKey first: it drops an IPv6 zone, which is free text of any
	// length, and keys the address by its /64.
	if key := SourceKey(source); len(key) <= 64 {
		return key
	}
	return overlongSource
}

func (a *SessionAuth) recentAttemptsLocked(key string, window time.Duration, now time.Time) []time.Time {
	bucket := a.attempts[key]
	if bucket == nil {
		return nil
	}
	cutoff := now.Add(-window)
	kept := bucket.at[:0:0]
	for _, at := range bucket.at {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	bucket.at = kept
	return kept
}

// sweepAttemptsLocked drops the buckets none of whose attempts count any
// more: each is kept until its own window has passed since its last charge.
// One shared cutoff would be wrong for the longer budgets. A refused request
// charges nothing, so an address that has used up its hourly passcodes would
// otherwise only have to keep quiet for the shorter window to start a fresh
// hour.
func (a *SessionAuth) sweepAttemptsLocked(now time.Time) {
	for key, bucket := range a.attempts {
		if bucket.touched.Before(now.Add(-bucket.window)) {
			delete(a.attempts, key)
		}
	}
}

func (a *SessionAuth) makeBucketRoomLocked() {
	for len(a.attempts) >= maxLoginBuckets {
		oldestKey := ""
		var oldest time.Time
		for key, bucket := range a.attempts {
			if oldestKey == "" || bucket.touched.Before(oldest) {
				oldestKey, oldest = key, bucket.touched
			}
		}
		if oldestKey == "" {
			return
		}
		delete(a.attempts, oldestKey)
	}
}

// sweepSessionsLocked persists the expiry sweep before changing the live map.
// It must be called with a.mu held.
func (a *SessionAuth) sweepSessionsLocked(now time.Time) error {
	var gone []string
	for key, found := range a.sessions {
		if now.After(found.expires) {
			gone = append(gone, key)
		}
	}
	return a.removeSessionsLocked(gone...)
}

func (a *SessionAuth) evictOldestSessionLocked() error {
	oldestKey := ""
	var oldest time.Time
	for key, session := range a.sessions {
		if oldestKey == "" || session.created.Before(oldest) {
			oldestKey, oldest = key, session.created
		}
	}
	if oldestKey != "" {
		return a.removeSessionsLocked(oldestKey)
	}
	return nil
}

// removeSessionsLocked is the single consistency boundary for token-based
// revocation. Persistence commits first; only then does the running process
// forget the same keys. It must be called with a.mu held.
func (a *SessionAuth) removeSessionsLocked(keys ...string) error {
	if err := a.store.remove(keys...); err != nil {
		return err
	}
	for _, key := range keys {
		delete(a.sessions, key)
		delete(a.stepUps, key)
	}
	return nil
}
