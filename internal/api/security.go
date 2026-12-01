package api

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Telesphorepo/Telesphorepo/internal/route"

	"github.com/Telesphorepo/Telesphorepo/internal/audit"
	"github.com/Telesphorepo/Telesphorepo/internal/auth"
	"github.com/Telesphorepo/Telesphorepo/internal/httpx"
	"github.com/Telesphorepo/Telesphorepo/internal/settings"
)

// registerSecurity mounts the two-step sign-in and the second-factor routes:
//
//	POST   /api/auth/login                   {username, password}
//	POST   /api/auth/login/passkey           → passkey options for the pending sign-in
//	POST   /api/auth/login/second            {totp_code | passkey | recovery_code}
//	GET    /api/security                     → factors overview
//	POST   /api/security/totp/begin          {name} → {setup_id, secret, otpauth_url}
//	POST   /api/security/totp/confirm        {setup_id, code}
//	DELETE /api/security/totp/{id}
//	POST   /api/security/passkeys/begin      → passkey creation options
//	POST   /api/security/passkeys/finish     {name, credential}
//	POST   /api/security/passkeys/assert     → passkey options for a fresh check (auth.ProofHeader)
//	DELETE /api/security/passkeys/{id}
//	POST   /api/security/recovery-codes      → {codes}
//
// The /api/security routes need a UI session of a local account (route.Setup): a session
// without the second factor it needs reaches them, to set the factor up. Adding or removing a
// factor and making new recovery codes needs, once the account has a factor, a proof of it
// (route.SetupFactor): a password alone never replaces a second factor.
func (a *API) registerSecurity(mux *route.Router) {
	mux.Handle("POST /api/auth/login", route.Public, a.loginPassword)
	mux.Handle("POST /api/auth/login/passkey", route.Public, a.loginPasskey)
	mux.Handle("POST /api/auth/login/second", route.Public, a.loginSecondFactor)

	mux.Handle("GET /api/security", route.Setup, a.getSecurity)
	mux.Handle("POST /api/security/totp/begin", route.SetupFactor, a.beginTOTP)
	mux.Handle("POST /api/security/totp/confirm", route.Setup, a.confirmTOTP)
	mux.Handle("DELETE /api/security/totp/{id}", route.SetupFactor, a.deleteTOTP)
	mux.Handle("POST /api/security/passkeys/begin", route.SetupFactor, a.beginPasskeyRegistration)
	mux.Handle("POST /api/security/passkeys/finish", route.Setup, a.finishPasskeyRegistration)
	mux.Handle("POST /api/security/passkeys/assert", route.Setup, a.beginPasskeyAssertion)
	mux.Handle("DELETE /api/security/passkeys/{id}", route.SetupFactor, a.deletePasskey)
	mux.Handle("POST /api/security/recovery-codes", route.SetupFactor, a.generateRecoveryCodes)
}

// sessionAnswer is the answer of a finished sign-in step: {session: SessionView}.
type sessionAnswer struct {
	Session *auth.SessionView `json:"session"`
}

// failSecondFactor maps second-factor errors, then falls back to fail.
func failSecondFactor(w http.ResponseWriter, r *http.Request, err error) {
	if d, ok := auth.RetryAfter(err); ok {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(d.Seconds())))))
	}
	switch {
	case errors.Is(err, auth.ErrLoginExpired):
		httpx.Error(w, r, http.StatusUnauthorized, "sign-in expired; enter your password again")
	case errors.Is(err, auth.ErrBadSecondFactor):
		httpx.Error(w, r, http.StatusUnauthorized, "second factor did not verify")
	case errors.Is(err, auth.ErrNoSecondFactor):
		httpx.Error(w, r, http.StatusForbidden, auth.ErrNoSecondFactor.Error())
	case errors.Is(err, auth.ErrPasskeysUnavailable):
		httpx.Error(w, r, http.StatusConflict, auth.ErrPasskeysUnavailable.Error())
	default:
		route.Fail(w, r, err)
	}
}

// loginPassword is the password step. A user with a second factor gets
// {"second_factor": true, "methods": ["totp","passkey","recovery"]} (the kinds the user has) and
// the pending sign-in cookie; anyone else gets {session: SessionView} and a session.
func (a *API) loginPassword(w http.ResponseWriter, r *http.Request, c *route.Call) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !a.kit.Decode(w, r, &in) {
		return
	}
	res, err := a.auth.Login(w, r, in.Username, in.Password)
	if err != nil {
		if errors.Is(err, auth.ErrNotFound) || errors.Is(err, auth.ErrInvalid) {
			err = auth.ErrBadCredentials
		}
		route.Fail(w, r, err)
		return
	}
	if res.Session == nil {
		httpx.WriteJSON(w, http.StatusOK, struct {
			SecondFactor bool     `json:"second_factor"`
			Methods      []string `json:"methods"`
		}{true, res.SecondFactor})
		return
	}
	a.adoptBaseURL(r, res.Session)
	httpx.WriteJSON(w, http.StatusOK, sessionAnswer{res.Session})
}

// adoptBaseURL saves base_url as the origin of r (httpx.Origin) when nothing set it yet (no stored
// value, no environment variable) and v is the full session of a person who may change it. A
// loopback host is not the public address (an SSH tunnel, a browser on the server itself). The
// settings service validates and audits the change like a PATCH, with the person as the actor.
func (a *API) adoptBaseURL(r *http.Request, v *auth.SessionView) {
	def := settings.BaseURL.Def()
	if v.SecondFactorRequired || !slices.Contains(v.Permissions, string(def.Group().Perm)) {
		return
	}
	snap := a.settings.Current()
	if settings.BaseURL.Get(snap) != "" || snap.Source(def.Key) != settings.SourceDefault {
		return
	}
	origin := httpx.Origin(r.Context())
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || loopbackHost(u.Hostname()) {
		return
	}
	raw, err := json.Marshal(origin)
	if err != nil {
		return
	}
	ctx := audit.WithActor(r.Context(), audit.Actor{Kind: audit.ActorUser, UserID: v.ID, Name: v.Username, IP: httpx.ClientIP(r)})
	if _, err := a.settings.Fill(ctx, def.Key, raw, v.ID, "first sign-in"); err != nil {
		a.h.Log.Warn("set base_url from the first sign-in", "err", err.Error())
	}
}

// loopbackHost reports whether host is localhost or a loopback or unspecified address.
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && (ip.Unmap().IsLoopback() || ip.IsUnspecified())
}

func (a *API) loginPasskey(w http.ResponseWriter, r *http.Request, c *route.Call) {
	opts, err := a.auth.LoginPasskeyOptions(r)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, opts)
}

func (a *API) loginSecondFactor(w http.ResponseWriter, r *http.Request, c *route.Call) {
	var in auth.SecondFactorInput
	if !a.kit.Decode(w, r, &in) {
		return
	}
	v, err := a.auth.LoginSecondFactor(w, r, in)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	a.adoptBaseURL(r, v)
	httpx.WriteJSON(w, http.StatusOK, sessionAnswer{v})
}

// localAccount requires the UI session (route.Setup) of a local account: an SSO account has no
// second factors of its own.
func localAccount(w http.ResponseWriter, r *http.Request, c *route.Call) (*auth.Principal, bool) {
	p := c.P
	if p.Kind != auth.KindLocal {
		httpx.Error(w, r, http.StatusForbidden, auth.ErrSSOAccount.Error())
		return nil, false
	}
	return p, true
}

func (a *API) getSecurity(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	f, err := a.auth.ListFactors(r.Context(), p.UserID)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, f)
}

func (a *API) beginTOTP(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !a.kit.Decode(w, r, &in) {
		return
	}
	setup, err := a.auth.BeginTOTP(r.Context(), p.UserID, in.Name)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, setup)
}

func (a *API) confirmTOTP(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	var in struct {
		SetupID string `json:"setup_id"`
		Code    string `json:"code"`
	}
	if !a.kit.Decode(w, r, &in) {
		return
	}
	f, err := a.auth.ConfirmTOTP(r.Context(), p.UserID, in.SetupID, in.Code)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, f)
}

func (a *API) deleteTOTP(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid id")
		return
	}
	if err := a.auth.DeleteTOTP(r.Context(), p.UserID, id); err != nil {
		failSecondFactor(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) beginPasskeyRegistration(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	opts, err := a.auth.BeginPasskeyRegistration(r.Context(), p.UserID)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, opts)
}

func (a *API) finishPasskeyRegistration(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	var in struct {
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	if !a.kit.Decode(w, r, &in) {
		return
	}
	pk, err := a.auth.FinishPasskeyRegistration(r.Context(), p.UserID, in.Name, in.Credential)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, pk)
}

// beginPasskeyAssertion starts a fresh passkey check, for a device approval or a manual
// publish session.
func (a *API) beginPasskeyAssertion(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	opts, err := a.auth.BeginPasskeyAssertion(r.Context(), p.UserID)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, opts)
}

func (a *API) deletePasskey(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid id")
		return
	}
	if err := a.auth.DeletePasskey(r.Context(), p.UserID, id); err != nil {
		failSecondFactor(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) generateRecoveryCodes(w http.ResponseWriter, r *http.Request, c *route.Call) {
	p, ok := localAccount(w, r, c)
	if !ok {
		return
	}
	codes, err := a.auth.GenerateRecoveryCodes(r.Context(), p.UserID)
	if err != nil {
		failSecondFactor(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, struct {
		Codes []string `json:"codes"`
	}{codes})
}
