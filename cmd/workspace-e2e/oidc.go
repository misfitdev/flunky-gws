package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/pubsub/v1"
)

type relyingParty struct {
	provider *oidc.Provider
	config   oauth2.Config
}

func (s *scenario) relyingParty(ctx context.Context, callback string) (*relyingParty, error) {
	issuer := strings.TrimRight(s.base, "/")
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery: %w", err)
	}
	config := oauth2.Config{
		ClientID: "e2e-" + rand.Text(), ClientSecret: rand.Text(), RedirectURL: callback,
		Endpoint: provider.Endpoint(), Scopes: []string{"openid", "email", "profile"},
	}
	body, err := json.Marshal(object{
		"client_id": config.ClientID, "client_secret": config.ClientSecret, "redirect_uris": []string{callback},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"_floci/fixtures/oidc/clients", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("register OIDC client: %s", res.Status)
	}
	return &relyingParty{provider: provider, config: config}, nil
}

type loginFlow struct {
	State, Nonce, Verifier string
}

func newLoginFlow() loginFlow {
	return loginFlow{State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier()}
}

func (rp *relyingParty) authorization(flow loginFlow, options ...oauth2.AuthCodeOption) string {
	return rp.config.AuthCodeURL(flow.State, append([]oauth2.AuthCodeOption{
		oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier),
	}, options...)...)
}

func (rp *relyingParty) exchange(ctx context.Context, values url.Values, flow loginFlow) (*oidc.IDToken, error) {
	if !sameSecret(values.Get("state"), flow.State) || values.Get("code") == "" {
		return nil, errors.New("invalid authorization response")
	}
	token, err := rp.config.Exchange(ctx, values.Get("code"), oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return nil, err
	}
	raw, _ := token.Extra("id_token").(string)
	idToken, err := rp.provider.Verifier(&oidc.Config{ClientID: rp.config.ClientID}).Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	if !sameSecret(idToken.Nonce, flow.Nonce) || idToken.VerifyAccessToken(token.AccessToken) != nil {
		return nil, errors.New("invalid nonce or access-token hash")
	}
	info, err := rp.provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil {
		return nil, err
	}
	if info.Subject != idToken.Subject || !info.EmailVerified {
		return nil, errors.New("userinfo did not match the signed identity")
	}
	return idToken, nil
}

func sameSecret(left, right string) bool {
	return left != "" && subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

// oidcLookup exercises the local/open joint mode. Its Directory client uses
// the floci-gcp bearer acquired by connect, independently of the OIDC client.
func (s *scenario) oidcLookup() error {
	st, err := load()
	if err != nil {
		return err
	}
	rp, err := s.relyingParty(s.ctx, "http://127.0.0.1:8099/callback")
	if err != nil {
		return err
	}
	flow := newLoginFlow()
	address := rp.authorization(flow, oauth2.SetAuthURLParam("login_hint", "e2e-destination@example.test"))
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	location, err := res.Location()
	if res.StatusCode != http.StatusSeeOther || err != nil {
		return fmt.Errorf("authorize login hint: %s", res.Status)
	}
	callback, err := url.Parse(rp.config.RedirectURL)
	if err != nil {
		return err
	}
	if location.Scheme != callback.Scheme || location.Host != callback.Host || location.EscapedPath() != callback.EscapedPath() ||
		location.User != nil || location.Fragment != "" {
		return errors.New("authorization redirect did not match the registered callback")
	}
	id, err := rp.exchange(s.ctx, location.Query(), flow)
	if err != nil {
		return err
	}
	if id.Subject != st.Destination {
		return errors.New("OIDC sub did not match the Directory user ID")
	}
	groups, err := s.dir.Groups.List().UserKey(id.Subject).Context(s.ctx).Do()
	if err != nil {
		return err
	}
	if len(groups.Groups) != 1 || groups.Groups[0].Id != st.Group {
		return errors.New("Directory groups did not match the OIDC subject")
	}
	return nil
}

var browserHome = template.Must(template.New("home").Parse(`<!doctype html>
<html lang="en"><meta charset="utf-8"><title>Workspace sign-in smoke test</title>
<main><h1>Workspace sign-in smoke test</h1>
{{if .}}<p>Signed in as {{.}}</p><form method="post" action="/publish"><button>Verify Pub/Sub</button></form>
{{else}}<a href="/login">Sign in with Google</a>{{end}}</main></html>`))

func (s *scenario) oidcBrowser() (runErr error) {
	browserEmail := "oidc-browser-" + strings.ToLower(rand.Text()) + "@example.test"
	user, err := s.dir.Users.Insert(&directory.User{
		PrimaryEmail: browserEmail, Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Browser", FamilyName: "E2E"},
	}).Context(s.ctx).Do()
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if err := s.dir.Users.Delete(user.Id).Context(ctx).Do(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("remove browser fixture user: %w", err))
		}
	}()
	address := "127.0.0.1:0"
	origin := os.Getenv("FLOCI_GWS_OIDC_E2E_ORIGIN")
	if origin != "" {
		// The container's port is published on host loopback by the test runner.
		address = ":8080"
	}
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	if origin == "" {
		origin = "http://" + listener.Addr().String()
	}
	rp, err := s.relyingParty(s.ctx, origin+"/callback")
	if err != nil {
		return err
	}
	session := rand.Text()
	mux := http.NewServeMux()
	cookie := func(w http.ResponseWriter, name, value string, age int) {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: value, MaxAge: age, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		})
	}
	signedIn := func(r *http.Request) bool {
		value, err := r.Cookie("oidc_e2e_session")
		return err == nil && sameSecret(value.Value, session)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		var email string
		if signedIn(r) {
			email = browserEmail
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = browserHome.Execute(w, email)
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		flow := newLoginFlow()
		// Random, base64url strings have no '.'; bind them to the initiating browser.
		cookie(w, "oidc_e2e_flow", flow.State+"."+flow.Nonce+"."+flow.Verifier, 90)
		http.Redirect(w, r, rp.authorization(flow), http.StatusSeeOther)
	})
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		value, err := r.Cookie("oidc_e2e_flow")
		if err != nil {
			http.Error(w, "Missing sign-in state", http.StatusBadRequest)
			return
		}
		parts := strings.Split(value.Value, ".")
		if len(parts) != 3 {
			http.Error(w, "Invalid sign-in state", http.StatusBadRequest)
			return
		}
		cookie(w, "oidc_e2e_flow", "", -1)
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		id, err := rp.exchange(ctx, r.URL.Query(), loginFlow{parts[0], parts[1], parts[2]})
		if err != nil || id.Subject != user.Id {
			fmt.Fprintln(os.Stderr, "OIDC callback verification failed:", err)
			http.Error(w, "Could not verify sign-in", http.StatusBadRequest)
			return
		}
		cookie(w, "oidc_e2e_session", session, 90)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /publish", func(w http.ResponseWriter, r *http.Request) {
		if !signedIn(r) {
			http.Error(w, "Sign in first", http.StatusUnauthorized)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if err := s.publishAndRead(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "Pub/Sub round trip:", err)
			http.Error(w, "Pub/Sub verification failed", http.StatusBadGateway)
			return
		}
		fmt.Fprintln(w, "Pub/Sub round trip passed")
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second,
		BaseContext: func(net.Listener) context.Context { return s.ctx }}
	drained := make(chan error, 1)
	stop := context.AfterFunc(s.ctx, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		err := server.Shutdown(ctx)
		if err != nil {
			err = errors.Join(err, server.Close())
		}
		drained <- err
	})
	defer stop()
	fmt.Println(origin, browserEmail)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-drained
}

func (s *scenario) publishAndRead(ctx context.Context) (runErr error) {
	suffix := strings.ToLower(rand.Text())
	topic := "projects/e2e-project/topics/oidc-" + suffix
	subscription := "projects/e2e-project/subscriptions/oidc-" + suffix
	message := base64.StdEncoding.EncodeToString([]byte("after browser sign-in"))
	if _, err := s.ps.Projects.Topics.Create(topic, &pubsub.Topic{}).Context(ctx).Do(); err != nil {
		return err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, err := s.ps.Projects.Topics.Delete(topic).Context(cleanupCtx).Do(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("delete Pub/Sub fixture topic: %w", err))
		}
	}()
	if _, err := s.ps.Projects.Subscriptions.Create(subscription, &pubsub.Subscription{Topic: topic, AckDeadlineSeconds: 10}).Context(ctx).Do(); err != nil {
		return err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, err := s.ps.Projects.Subscriptions.Delete(subscription).Context(cleanupCtx).Do(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("delete Pub/Sub fixture subscription: %w", err))
		}
	}()
	return s.publishAndVerify(ctx, topic, subscription, message)
}

func (s *scenario) publishAndVerify(ctx context.Context, topic, subscription, message string) error {
	published, err := s.ps.Projects.Topics.Publish(topic, &pubsub.PublishRequest{
		Messages: []*pubsub.PubsubMessage{{Data: message}},
	}).Context(ctx).Do()
	if err != nil {
		return err
	}
	if len(published.MessageIds) != 1 || published.MessageIds[0] == "" {
		return errors.New("publish did not return one message ID")
	}
	id := published.MessageIds[0]
	for {
		pulled, err := s.ps.Projects.Subscriptions.Pull(subscription, &pubsub.PullRequest{
			MaxMessages: 1, ReturnImmediately: true,
		}).Context(ctx).Do()
		if err != nil {
			return err
		}
		for _, received := range pulled.ReceivedMessages {
			if received == nil || received.Message == nil {
				return errors.New("pull returned an incomplete message")
			}
			if received.Message.MessageId != id {
				continue
			}
			if received.Message.Data != message || received.AckId == "" {
				return fmt.Errorf("incorrect readback for published message %s", id)
			}
			_, err := s.ps.Projects.Subscriptions.Acknowledge(subscription, &pubsub.AcknowledgeRequest{
				AckIds: []string{received.AckId},
			}).Context(ctx).Do()
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("published message %s was not read back: %w", id, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
