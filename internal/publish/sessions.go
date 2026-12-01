package publish

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Telesphorepo/Telesphorepo/internal/audit"
	"github.com/Telesphorepo/Telesphorepo/internal/auth"
	"github.com/Telesphorepo/Telesphorepo/internal/perm"
	"github.com/Telesphorepo/Telesphorepo/internal/publish/dbq"
	"github.com/Telesphorepo/Telesphorepo/internal/repos"
	"github.com/Telesphorepo/Telesphorepo/internal/token"
)

const (
	nonceTTL = 60 * time.Second // a one-repo nonce
	// signedPrefix starts the message a device signs to mint a session.
	signedPrefix = "telesphorepo publish v1\n"
	// challengePrefix starts the message a device signs to ask for a token exchange nonce.
	challengePrefix = "telesphorepo challenge v1\n"
)

// Minted is a new publish session. Token is shown once; it is the HTTP Basic password (any
// username) for the publish, and it also reads the repo. Format and Kind are those of the repo,
// so a client picks the publish command of the format.
type Minted struct {
	ID         int64     `json:"id"`
	Token      string    `json:"token"`
	Repo       string    `json:"repo"`
	Format     string    `json:"format"`
	Kind       string    `json:"kind"`
	ExpiresAt  time.Time `json:"expires_at"`
	RenewalKey string    `json:"renewal_key,omitempty"`

	// For the audit log; not in the JSON answer.
	RepoID  int64  `json:"-"`
	UserID  int64  `json:"-"` // 0 for a CI session
	Subject string `json:"-"` // the username, or the CI token's sub
	Via     string `json:"-"`
	// Reused is a session that an earlier mint with the same credential opened.
	Reused bool `json:"-"`

	Session *auth.PublishSession `json:"-"` // the open session, as the access engine sees it
}

// SessionInfo is a publish session in a user's session list or the admin publish log. State is
// "open", "closed" or "expired".
type SessionInfo struct {
	ID         int64      `json:"id"`
	Repo       string     `json:"repo"`
	Via        string     `json:"via"`
	Subject    string     `json:"subject"`
	Username   string     `json:"username,omitempty"`
	DeviceID   *int64     `json:"device_id"`
	DeviceName string     `json:"device_name,omitempty"`
	TrustID    *int64     `json:"trust_id"`
	TrustName  string     `json:"trust_name,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	ClosedAt   *time.Time `json:"closed_at"`
	State      string     `json:"state"`
}

func unixTime(n int64) time.Time { return time.Unix(n, 0).UTC() }

func unixPtr(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := unixTime(n.Int64)
	return &t
}

func idPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

func sessionState(closed sql.NullInt64, expires, now int64) string {
	switch {
	case closed.Valid:
		return "closed"
	case expires <= now:
		return "expired"
	}
	return "open"
}

// beforeCursor turns an id cursor (0: first page) into the exclusive upper bound of a
// newest-first keyset page.
func beforeCursor(after int64) int64 {
	if after <= 0 {
		return math.MaxInt64
	}
	return after
}

// mint creates a session on q (a transaction or the write pool), with the build record of a CI
// token (0: none). It retries on the rare collision of the 48-bit public id.
func (s *Service) mint(ctx context.Context, repo *repos.Repo, via string, userID, deviceID int64, subject string, renewable bool) (*Minted, error) {
	if !renewable {
		return s.mintKeyed(ctx, s.wq, repo, via, userID, deviceID, 0, 0, subject, "", false)
	}
	var out *Minted
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = s.mintKeyed(ctx, dbq.New(tx), repo, via, userID, deviceID, 0, 0, subject, "", true)
		return err
	})
	return out, err
}

// mintKeyed is mint. With a token exchange nonce, the secret of the token is exchangeSecret of
// the nonce and the public id, so a later exchange with the same nonce gives the same token.
func (s *Service) mintKeyed(ctx context.Context, q *dbq.Queries, repo *repos.Repo, via string, userID, deviceID, trustID, buildID int64, subject, nonce string, renewable bool) (*Minted, error) {
	now := time.Now()
	exp := now.Add(s.sessionTTL())
	for range 3 {
		pid, secret, tok := token.Mint(TokenPrefix)
		if nonce != "" {
			secret = exchangeSecret(nonce, pid)
			tok = string(TokenPrefix) + "_" + pid + "_" + secret
		}
		id, err := q.CreatePublishSession(ctx, dbq.CreatePublishSessionParams{
			PublicID: pid, SecretHash: token.Hash(secret), RepoID: repo.ID,
			UserID: nullID(userID), DeviceID: nullID(deviceID), TrustID: nullID(trustID), BuildID: nullID(buildID),
			Via: via, Subject: subject, CreatedAt: now.Unix(), ExpiresAt: exp.Unix(),
		})
		if isUnique(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var renewalKey string
		if renewable {
			renewalKey = randomString(32)
			if err := q.CreatePublishRenewal(ctx, dbq.CreatePublishRenewalParams{
				SessionID: id, SecretHash: token.Hash(renewalKey),
			}); err != nil {
				return nil, err
			}
		}
		return &Minted{ID: id, Token: tok, Repo: repo.Name, Format: repo.Format, Kind: repo.Kind, ExpiresAt: unixTime(exp.Unix()), RenewalKey: renewalKey,
			RepoID: repo.ID, UserID: userID, Subject: subject, Via: via,
			Session: &auth.PublishSession{ID: id, RepoID: repo.ID, Via: via, Subject: subject, BuildID: buildID, DeviceID: deviceID,
				Expires: unixTime(exp.Unix())}}, nil
	}
	return nil, errors.New("publish session id collision")
}

// usableDevice loads a device that may mint sessions: not revoked, not expired, and owned by an
// enabled account.
func (s *Service) usableDevice(ctx context.Context, id int64, now int64) (dbq.GetDeviceRow, error) {
	d, err := s.rq.GetDevice(ctx, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return d, errorf(ErrDenied, "unknown device; enroll again")
	case err != nil:
		return d, err
	case d.RevokedAt.Valid:
		return d, errorf(ErrDenied, "device revoked; enroll again")
	case d.ExpiresAt <= now:
		return d, errorf(ErrDenied, "device expired; enroll again")
	case d.Disabled:
		return d, errorf(ErrDenied, "account disabled")
	}
	return d, nil
}

// DevicePrincipal is the auth.DeviceLoader of core bearer tokens: the CredDevice principal of
// device id with its user's current name, kind and permissions, or auth.ErrBadCredentials when
// the device is unknown, revoked or expired, or its user is disabled.
func (s *Service) DevicePrincipal(ctx context.Context, id int64) (*auth.Principal, error) {
	d, err := s.usableDevice(ctx, id, time.Now().Unix())
	if errors.Is(err, ErrDenied) {
		return nil, auth.ErrBadCredentials
	}
	if err != nil {
		return nil, err
	}
	return &auth.Principal{Cred: auth.CredDevice, UserID: d.UserID, Username: d.Username, Kind: d.UserKind,
		Perms: perm.Joined(d.Perms), DeviceID: d.ID}, nil
}

// Challenge returns a single-use nonce (60 s) that the device signs to mint a session for one
// repo, and its expiry.
func (s *Service) Challenge(ctx context.Context, deviceID int64) (string, time.Time, error) {
	return s.challenge(ctx, deviceID, false, "", ChallengeProof{})
}

// ExchangeChallenge returns a nonce for a token exchange of a format, and its expiry: the device
// signs it over the repo "*". The proof lives as long as a publish session (publish.session_ttl),
// so a client such as a Docker credential helper sends it on each token request of one push.
// Minter.Mint with the proof mints one session per repo and gives that session back on each later
// request while it is open (DeviceProof). keep is a nonce that the client holds: when it is a
// token exchange nonce of the device that has not expired, the answer is keep, so all token
// requests of one push get the same session. Else the answer is a new nonce, and proof must show
// that the caller holds the device key: a nonce lives up to publish.session_ttl, so the server
// writes one only for the device.
func (s *Service) ExchangeChallenge(ctx context.Context, deviceID int64, keep string, proof ChallengeProof) (string, time.Time, error) {
	return s.challenge(ctx, deviceID, true, keep, proof)
}

// ChallengeProof is the device signature of a request for a new token exchange nonce: Signature
// signs ChallengeMessage(device id, TS), and TS is the Unix time of the request.
type ChallengeProof struct {
	TS        int64
	Signature string
}

// challengeSkew is how far the time of a ChallengeProof may be from the server's time.
const challengeSkew = 5 * time.Minute

// ChallengeMessage is what a device signs with Ed25519 to ask for a new token exchange nonce.
func ChallengeMessage(deviceID, ts int64) []byte {
	return []byte(challengePrefix + strconv.FormatInt(deviceID, 10) + "\n" + strconv.FormatInt(ts, 10))
}

func (s *Service) challenge(ctx context.Context, deviceID int64, exchange bool, keep string, proof ChallengeProof) (string, time.Time, error) {
	now := time.Now().Unix()
	d, err := s.usableDevice(ctx, deviceID, now)
	if err != nil {
		return "", time.Time{}, err
	}
	if exchange && keep != "" {
		exp, err := s.rq.GetDeviceExchangeNonce(ctx, dbq.GetDeviceExchangeNonceParams{
			IDHash: hashBytes([]byte(keep)), DeviceID: deviceID, Now: now,
		})
		if err == nil {
			return keep, unixTime(exp), nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", time.Time{}, err
		}
	}
	if exchange {
		skew := now - proof.TS
		sig, err := decodeB64URL(proof.Signature)
		if skew > int64(challengeSkew/time.Second) || -skew > int64(challengeSkew/time.Second) {
			return "", time.Time{}, errorf(ErrDenied, "the time of the device signature differs from the server time by more than 5 minutes")
		}
		if err != nil || len(d.PublicKey) != ed25519.PublicKeySize ||
			!ed25519.Verify(ed25519.PublicKey(d.PublicKey), ChallengeMessage(deviceID, proof.TS), sig) {
			return "", time.Time{}, errorf(ErrDenied, "bad device signature")
		}
	}
	ttl := nonceTTL
	if exchange {
		ttl = s.sessionTTL()
	}
	nonce := randomString(32)
	exp := now + int64(ttl/time.Second)
	if err := s.wq.CreateNonce(ctx, dbq.CreateNonceParams{
		IDHash: hashBytes([]byte(nonce)), DeviceID: deviceID, Exchange: boolInt(exchange), ExpiresAt: exp,
	}); err != nil {
		return "", time.Time{}, err
	}
	return nonce, unixTime(exp), nil
}

// SignedMessage is what a device signs with Ed25519 to mint a session for repo.
func SignedMessage(nonce string, deviceID int64, repo string) []byte {
	return []byte(signedPrefix + nonce + "\n" + strconv.FormatInt(deviceID, 10) + "\n" + repo)
}

// exchangeSecret is the secret of the session token that a token exchange nonce minted with the
// public id pid: HMAC-SHA256 keyed with the nonce. Only the holder of the nonce (the device, or a
// client it gave its proof to) derives it, and a proof with the nonce mints sessions already.
func exchangeSecret(nonce, pid string) string {
	m := hmac.New(sha256.New, []byte(nonce))
	m.Write([]byte("telesphorepo exchange session v1\n" + pid))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func decodeB64URL(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	return base64.RawURLEncoding.DecodeString(s)
}

type sessionRenewal struct {
	ValidForMS   int64 `json:"valid_for_ms"`
	RenewAfterMS int64 `json:"renew_after_ms"`
}

// RenewSession requires both the live publish token and the separate renewal key.
func (s *Service) RenewSession(ctx context.Context, p *auth.Principal, id int64, key string) (sessionRenewal, error) {
	denied := errorf(ErrDenied, "invalid or ended publish session renewal")
	if !p.Is(auth.CredPublish) || p.Publish.ID != id || len(key) != 43 {
		return sessionRenewal{}, denied
	}
	hash, err := s.rq.GetPublishRenewal(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !token.Check(hash, key)) {
		return sessionRenewal{}, denied
	}
	if err != nil {
		return sessionRenewal{}, err
	}
	window := max(time.Second, min(90*time.Second, s.sessionTTL().Truncate(time.Second)))
	expires, err := s.wq.RenewPublishSession(ctx, dbq.RenewPublishSessionParams{
		ID: id, WindowSeconds: int64(window / time.Second), MaxAgeSeconds: int64(SessionMaxAge.Get(s.settings.Current()) / time.Second),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return sessionRenewal{}, denied
	}
	if err != nil {
		return sessionRenewal{}, err
	}
	validFor := time.Until(unixTime(expires))
	return sessionRenewal{
		ValidForMS:   validFor.Milliseconds(),
		RenewAfterMS: min(20*time.Second, window/4, validFor/4).Milliseconds(),
	}, nil
}

// CloseSession ends session id for p, the principal of that session's token (a token of another
// session is refused), and records publish.session.close. A session that ended meanwhile stays
// as it is.
func (s *Service) CloseSession(ctx context.Context, p *auth.Principal, id int64) error {
	if !p.Is(auth.CredPublish) || p.Publish.ID != id {
		return errorf(ErrDenied, "the token does not belong to this publish session")
	}
	n, err := s.wq.ClosePublishSession(ctx, dbq.ClosePublishSessionParams{ClosedAt: nullID(time.Now().Unix()), ID: id})
	if err != nil || n == 0 {
		return err
	}
	name := ""
	if repo, err := s.repos.ByID(ctx, p.Publish.RepoID); err == nil {
		name = repo.Name
	}
	_ = s.audit.Record(ctx, audit.Event{Action: ActionSessionClose, RepoID: p.Publish.RepoID, Repo: name,
		Target: strconv.FormatInt(id, 10), Detail: map[string]any{"via": p.Publish.Via}})
	return nil
}

// UserSessions returns a newest-first keyset page of a user's sessions: ids below after (0:
// first page). next is the cursor of the next page, 0 at the end.
func (s *Service) UserSessions(ctx context.Context, userID, after int64, limit int) ([]SessionInfo, int64, error) {
	rows, err := s.rq.ListUserPublishSessions(ctx, dbq.ListUserPublishSessionsParams{
		UserID: nullID(userID), Before: beforeCursor(after), Limit: int64(limit),
	})
	if err != nil {
		return nil, 0, err
	}
	now := time.Now().Unix()
	out := make([]SessionInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, SessionInfo{
			ID: r.ID, Repo: r.Repo, Via: r.Via, Subject: r.Subject,
			DeviceID: idPtr(r.DeviceID), DeviceName: r.DeviceName.String,
			CreatedAt: unixTime(r.CreatedAt), ExpiresAt: unixTime(r.ExpiresAt), ClosedAt: unixPtr(r.ClosedAt),
			State: sessionState(r.ClosedAt, r.ExpiresAt, now),
		})
	}
	return out, nextID(len(rows), limit, func() int64 { return rows[len(rows)-1].ID }), nil
}

// LogFilter keeps the sessions of the publish log of one repo (by name) and of one person (by
// username); "" keeps every one.
type LogFilter struct {
	Repo, User string
}

// Log returns a newest-first keyset page of every session that f keeps (the admin publish log).
// Each filter reads its own index: publish_sessions_repo, publish_sessions_user, or both through
// publish_sessions_user_repo.
func (s *Service) Log(ctx context.Context, f LogFilter, after int64, limit int) ([]SessionInfo, int64, error) {
	var repoID, userID int64
	if f.Repo != "" {
		r, err := s.repos.ByName(ctx, f.Repo)
		if errors.Is(err, repos.ErrNotFound) {
			return []SessionInfo{}, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		repoID = r.ID
	}
	if f.User != "" {
		u, err := s.auth.GetUser(ctx, f.User)
		if errors.Is(err, auth.ErrNotFound) {
			return []SessionInfo{}, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		userID = u.ID
	}
	before, n := beforeCursor(after), int64(limit)
	var rows []dbq.ListPublishLogRow
	var err error
	switch {
	case repoID != 0 && userID != 0:
		var found []dbq.ListPublishLogOfUserRepoRow
		found, err = s.rq.ListPublishLogOfUserRepo(ctx, dbq.ListPublishLogOfUserRepoParams{UserID: nullID(userID), RepoID: repoID,
			Before: before, Limit: n})
		for _, r := range found {
			rows = append(rows, dbq.ListPublishLogRow(r))
		}
	case repoID != 0:
		var found []dbq.ListPublishLogOfRepoRow
		found, err = s.rq.ListPublishLogOfRepo(ctx, dbq.ListPublishLogOfRepoParams{RepoID: repoID, Before: before, Limit: n})
		for _, r := range found {
			rows = append(rows, dbq.ListPublishLogRow(r))
		}
	case userID != 0:
		var found []dbq.ListPublishLogOfUserRow
		found, err = s.rq.ListPublishLogOfUser(ctx, dbq.ListPublishLogOfUserParams{UserID: nullID(userID), Before: before, Limit: n})
		for _, r := range found {
			rows = append(rows, dbq.ListPublishLogRow(r))
		}
	default:
		rows, err = s.rq.ListPublishLog(ctx, dbq.ListPublishLogParams{Before: before, Limit: n})
	}
	if err != nil {
		return nil, 0, err
	}
	now := time.Now().Unix()
	out := make([]SessionInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, SessionInfo{
			ID: r.ID, Repo: r.Repo, Via: r.Via, Subject: r.Subject, Username: r.Username.String,
			DeviceID: idPtr(r.DeviceID), DeviceName: r.DeviceName.String,
			TrustID: idPtr(r.TrustID), TrustName: r.TrustName.String,
			CreatedAt: unixTime(r.CreatedAt), ExpiresAt: unixTime(r.ExpiresAt), ClosedAt: unixPtr(r.ClosedAt),
			State: sessionState(r.ClosedAt, r.ExpiresAt, now),
		})
	}
	return out, nextID(len(rows), limit, func() int64 { return rows[len(rows)-1].ID }), nil
}

// nextID is the cursor after a full page, 0 after a short one.
func nextID(n, limit int, last func() int64) int64 {
	if n == 0 || n < limit {
		return 0
	}
	return last()
}
