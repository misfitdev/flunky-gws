// workspace-e2e is a repository-owned black-box scenario using official clients.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
	transfer "google.golang.org/api/admin/datatransfer/v1"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/cloudidentity/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"
	"google.golang.org/api/sheets/v4"
)

const groupEmail = "e2e-group@example.test"
const replayEmail = "e2e-replay@example.test"
const channelID = "e2e-channel"
const channelToken = "e2e-channel-token"

type object = map[string]any
type state struct {
	Group, Source, Destination, Sheet, File, Event, Transfer string
	Channel                                                  *reports.Channel
}
type notice struct {
	Channel, State, Number string
	Body                   []byte
	Token                  string
}
type observed struct {
	base  http.RoundTripper
	token string
	count atomic.Int64
}

func (t *observed) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Authorization") != "Bearer "+t.token {
		return nil, errors.New("exchanged bearer was not propagated")
	}
	t.count.Add(1)
	return t.base.RoundTrip(r)
}

type scenario struct {
	ctx      context.Context
	base     string
	http     *http.Client
	observed *observed
	dir      *directory.Service
	rep      *reports.Service
	settings *groupssettings.Service
	ci       *cloudidentity.Service
	sheets   *sheets.Service
	transfer *transfer.Service
	ps       *pubsub.Service
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) != 2 {
		return errors.New("usage: workspace-e2e seed|verify|queue|replay|finish|oidc-lookup|oidc-browser")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s, err := connect(ctx)
	if err != nil {
		return err
	}
	switch os.Args[1] {
	case "seed":
		err = s.seed()
	case "verify":
		err = s.verify(false)
	case "queue":
		err = s.queue()
	case "replay":
		err = s.verify(true)
	case "finish":
		err = s.finish()
	case "oidc-lookup":
		err = s.oidcLookup()
	case "oidc-browser":
		err = s.oidcBrowser()
	default:
		err = errors.New("unknown E2E stage")
	}
	if err == nil && s.observed.count.Load() == 0 {
		return errors.New("no authenticated SDK requests observed")
	}
	if err == nil {
		fmt.Println("PASS:", os.Args[1])
	}
	return err
}
func connect(ctx context.Context) (*scenario, error) {
	base := strings.TrimRight(os.Getenv("FLOCI_GWS_ENDPOINT"), "/") + "/"
	gcp := strings.TrimRight(os.Getenv("FLOCI_GCP_ENDPOINT"), "/") + "/"
	for _, endpoint := range []string{base, gcp} {
		u, e := url.Parse(endpoint)
		if e != nil || u.Scheme != "http" || !(u.Hostname() == "floci-gws" || u.Hostname() == "workspace.test" || u.Hostname() == "floci-gcp" || u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") {
			return nil, fmt.Errorf("E2E requires explicit local HTTP endpoints: %q", endpoint)
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	cfg := jwt.Config{Email: "e2e@e2e-project.iam.gserviceaccount.com", PrivateKey: pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), Scopes: []string{directory.AdminDirectoryGroupScope}, TokenURL: gcp + "token"}
	src := cfg.TokenSource(ctx)
	token, err := src.Token()
	if err != nil {
		return nil, fmt.Errorf("JWT exchange: %w", err)
	}
	if !strings.HasPrefix(token.AccessToken, "floci-gcp-") {
		return nil, errors.New("unexpected local token response")
	}
	observer := &observed{base: http.DefaultTransport, token: token.AccessToken}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &oauth2.Transport{Source: src, Base: observer}}
	opts := []option.ClientOption{option.WithEndpoint(base), option.WithHTTPClient(client)}
	s := &scenario{ctx: ctx, base: base, http: client, observed: observer}
	if s.dir, err = directory.NewService(ctx, opts...); err != nil {
		return nil, err
	}
	if s.rep, err = reports.NewService(ctx, opts...); err != nil {
		return nil, err
	}
	if s.ci, err = cloudidentity.NewService(ctx, opts...); err != nil {
		return nil, err
	}
	if s.sheets, err = sheets.NewService(ctx, opts...); err != nil {
		return nil, err
	}
	if s.transfer, err = transfer.NewService(ctx, opts...); err != nil {
		return nil, err
	}
	if s.settings, err = groupssettings.NewService(ctx, option.WithEndpoint(base+"groups/v1/groups/"), option.WithHTTPClient(client)); err != nil {
		return nil, err
	}
	if s.ps, err = pubsub.NewService(ctx, option.WithEndpoint(gcp), option.WithHTTPClient(client)); err != nil {
		return nil, err
	}
	return s, nil
}
func evidence() string {
	if p := os.Getenv("FLOCI_GWS_EVIDENCE_DIR"); p != "" {
		return p
	}
	return "/evidence"
}
func save(name string, value any) error {
	raw, e := json.Marshal(value)
	if e != nil {
		return e
	}
	return os.WriteFile(evidence()+"/"+name, raw, 0600)
}
func load() (*state, error) {
	raw, e := os.ReadFile(evidence() + "/ids.json")
	if e != nil {
		return nil, e
	}
	var st state
	e = json.Unmarshal(raw, &st)
	return &st, e
}
func (s *scenario) request(method, path string, body any) (object, error) {
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(s.ctx, method, s.base+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s returned %s", method, path, response.Status)
	}
	var out object
	err = json.NewDecoder(response.Body).Decode(&out)
	return out, err
}
func (s *scenario) snapshot() error {
	value, e := s.request(http.MethodGet, "_floci/state", nil)
	if e != nil {
		return e
	}
	return save("expected.json", value)
}
func (s *scenario) unchanged(before object) error {
	after, e := s.request(http.MethodGet, "_floci/state", nil)
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(before, after) {
		return errors.New("rejected request changed state")
	}
	return nil
}
func code(err error, want int) error {
	var ae *googleapi.Error
	if !errors.As(err, &ae) || ae.Code != want {
		return fmt.Errorf("expected HTTP %d, got %v", want, err)
	}
	return nil
}
func callback() (chan notice, *http.Server, <-chan error) {
	messages := make(chan notice, 16)
	done := make(chan error, 1)
	server := &http.Server{Addr: ":8099", ReadHeaderTimeout: 3 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, "invalid body", 400)
			return
		}
		select {
		case messages <- notice{r.Header.Get("X-Goog-Channel-ID"), r.Header.Get("X-Goog-Resource-State"), r.Header.Get("X-Goog-Message-Number"), body, r.Header.Get("X-Goog-Channel-Token")}:
			w.WriteHeader(204)
		default:
			http.Error(w, "receiver full", 503)
		}
	})}
	go func() { done <- server.ListenAndServe() }()
	return messages, server, done
}
func (s *scenario) wait(messages <-chan notice, done <-chan error, event, number, email string) error {
	select {
	case e := <-done:
		return fmt.Errorf("callback server: %w", e)
	case <-s.ctx.Done():
		return s.ctx.Err()
	case n := <-messages:
		if n.Channel != channelID || n.State != event || n.Number != number || n.Token != channelToken {
			return fmt.Errorf("unexpected notice: channel=%s state=%s number=%s", n.Channel, n.State, n.Number)
		}
		if event == "sync" {
			if len(n.Body) != 0 {
				return errors.New("sync had a payload")
			}
			return nil
		}
		var activity reports.Activity
		if err := json.Unmarshal(n.Body, &activity); err != nil {
			return err
		}
		if activity.Kind != "admin#reports#activity" || len(activity.Events) != 1 || activity.Events[0].Name != event {
			return errors.New("incorrect activity payload")
		}
		for _, p := range activity.Events[0].Parameters {
			if p.Name == "GROUP_EMAIL" && p.Value == email {
				return nil
			}
		}
		return errors.New("activity payload missing target group")
	}
}
func (s *scenario) seed() error {
	messages, server, done := callback()
	defer server.Close()
	// Registration can retry until the server has started; the SDK call also
	// establishes that the emulator can resolve this application's network alias.
	ch, err := s.rep.Activities.Watch("all", "admin", &reports.Channel{Id: channelID, Type: "web_hook", Address: "http://workspace-e2e:8099/hook", Token: channelToken, Payload: true}).EventName("CREATE_GROUP").Context(s.ctx).Do()
	if err != nil {
		return err
	}
	if err = s.wait(messages, done, "sync", "1", ""); err != nil {
		return err
	}
	group, err := s.dir.Groups.Insert(&directory.Group{Email: groupEmail, Name: "E2E Group"}).Context(s.ctx).Do()
	if err != nil {
		return err
	}
	if err = s.wait(messages, done, "CREATE_GROUP", "2", groupEmail); err != nil {
		return err
	}
	st := &state{Group: group.Id, Channel: ch}
	for _, spec := range []struct {
		email, name string
		id          *string
	}{{"e2e-source@example.test", "Source", &st.Source}, {"e2e-destination@example.test", "Destination", &st.Destination}} {
		user, e := s.dir.Users.Insert(&directory.User{PrimaryEmail: spec.email, Password: "test-only-password", Name: &directory.UserName{GivenName: spec.name, FamilyName: "E2E"}}).Context(s.ctx).Do()
		if e != nil {
			return e
		}
		*spec.id = user.Id
	}
	if _, err = s.dir.Members.Insert(st.Group, &directory.Member{Email: "e2e-destination@example.test", Role: "MEMBER"}).Context(s.ctx).Do(); err != nil {
		return err
	}
	if _, err = s.dir.Members.Patch(st.Group, st.Destination, &directory.Member{Role: "MANAGER"}).Context(s.ctx).Do(); err != nil {
		return err
	}
	if _, err = s.settings.Groups.Update(groupEmail, &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "NONE_CAN_POST"}).Context(s.ctx).Do(); err != nil {
		return err
	}
	name := "groups/" + st.Group
	if _, err = s.ci.Groups.Patch(name, &cloudidentity.Group{Labels: map[string]string{"cloudidentity.googleapis.com/groups.discussion_forum": "", "cloudidentity.googleapis.com/groups.security": ""}}).UpdateMask("labels").Context(s.ctx).Do(); err != nil {
		return err
	}
	sheet, err := s.sheets.Spreadsheets.Create(&sheets.Spreadsheet{Properties: &sheets.SpreadsheetProperties{Title: "E2E Organization"}}).Context(s.ctx).Do()
	if err != nil {
		return err
	}
	st.Sheet = sheet.SpreadsheetId
	if _, err = s.sheets.Spreadsheets.Values.Update(st.Sheet, "Sheet1!A1", &sheets.ValueRange{Values: [][]any{{"Name", "Manager"}, {"Chief", ""}, {"Report", "Chief"}}}).ValueInputOption("RAW").Context(s.ctx).Do(); err != nil {
		return err
	}
	if _, err = s.sheets.Spreadsheets.BatchUpdate(st.Sheet, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{{AddChart: &sheets.AddChartRequest{Chart: &sheets.EmbeddedChart{Spec: &sheets.ChartSpec{Title: "E2E", OrgChart: &sheets.OrgChartSpec{Labels: &sheets.ChartData{SourceRange: &sheets.ChartSourceRange{Sources: []*sheets.GridRange{{SheetId: 0, StartRowIndex: 1, EndRowIndex: 3, EndColumnIndex: 1}}}}}}, Position: &sheets.EmbeddedObjectPosition{NewSheet: true}}}}}}).Context(s.ctx).Do(); err != nil {
		return err
	}
	for _, spec := range []struct {
		path string
		body object
		id   *string
	}{{"drive/files", object{"ownerUserId": st.Source, "shared": true}, &st.File}, {"calendar/events", object{"ownerUserId": st.Source, "startTime": "2099-01-01T00:00:00Z", "private": false, "primaryCalendar": true, "hasGuestOrResource": true}, &st.Event}} {
		result, e := s.request(http.MethodPost, "_floci/fixtures/"+spec.path, spec.body)
		if e != nil {
			return e
		}
		id, ok := result["id"].(string)
		if !ok {
			return errors.New("missing fixture ID")
		}
		*spec.id = id
	}
	moved, err := s.transfer.Transfers.Insert(&transfer.DataTransfer{OldOwnerUserId: st.Source, NewOwnerUserId: st.Destination, ApplicationDataTransfers: []*transfer.ApplicationDataTransfer{{ApplicationId: 55656082996}, {ApplicationId: 435070579839}}}).Context(s.ctx).Do()
	if err != nil {
		return err
	}
	st.Transfer = moved.Id
	if _, err = s.dir.Users.Patch(st.Source, &directory.User{Suspended: true}).Context(s.ctx).Do(); err != nil {
		return err
	}
	before, err := s.request(http.MethodGet, "_floci/state", nil)
	if err != nil {
		return err
	}
	_, err = s.dir.Groups.Insert(&directory.Group{Email: groupEmail, Name: "Duplicate"}).Context(s.ctx).Do()
	if err = code(err, 409); err != nil {
		return err
	}
	if err = s.unchanged(before); err != nil {
		return err
	}
	_, err = s.dir.Members.Patch(st.Group, st.Destination, &directory.Member{Role: "INVALID"}).Context(s.ctx).Do()
	if err = code(err, 400); err != nil {
		return err
	}
	if err = s.unchanged(before); err != nil {
		return err
	}
	_, err = s.sheets.Spreadsheets.BatchUpdate(st.Sheet, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{{DeleteSheet: &sheets.DeleteSheetRequest{SheetId: 0}}}}).Context(s.ctx).Do()
	if err = code(err, 501); err != nil {
		return err
	}
	if err = s.unchanged(before); err != nil {
		return err
	}
	topic := "projects/e2e-project/topics/e2e-events"
	subscription := "projects/e2e-project/subscriptions/e2e-events"
	if _, err = s.ps.Projects.Topics.Create(topic, &pubsub.Topic{}).Context(s.ctx).Do(); err != nil {
		return err
	}
	if _, err = s.ps.Projects.Subscriptions.Create(subscription, &pubsub.Subscription{Topic: topic, AckDeadlineSeconds: 10}).Context(s.ctx).Do(); err != nil {
		return err
	}
	if err = save("ids.json", st); err != nil {
		return err
	}
	return s.snapshot()
}
func (s *scenario) verify(replay bool) error {
	st, err := load()
	if err != nil {
		return err
	}
	expected, err := os.ReadFile(evidence() + "/expected.json")
	if err != nil {
		return err
	}
	var before object
	if err = json.Unmarshal(expected, &before); err != nil {
		return err
	}
	if err = s.unchanged(before); err != nil {
		return fmt.Errorf("restart snapshot: %w", err)
	}
	if replay {
		messages, server, done := callback()
		defer server.Close()
		if err = s.wait(messages, done, "CREATE_GROUP", "3", replayEmail); err != nil {
			return fmt.Errorf("replay: %w", err)
		}
	}
	member, err := s.dir.Members.Get(st.Group, st.Destination).Context(s.ctx).Do()
	if err != nil || member.Role != "MANAGER" {
		return fmt.Errorf("member readback: %#v %v", member, err)
	}
	settings, err := s.settings.Groups.Get(groupEmail).Context(s.ctx).Do()
	if err != nil || settings.ArchiveOnly != "true" || settings.WhoCanPostMessage != "NONE_CAN_POST" {
		return fmt.Errorf("settings readback: %#v %v", settings, err)
	}
	group, err := s.ci.Groups.Get("groups/" + st.Group).Context(s.ctx).Do()
	if err != nil {
		return err
	}
	if _, ok := group.Labels["cloudidentity.googleapis.com/groups.security"]; !ok {
		return errors.New("security label missing")
	}
	values, err := s.sheets.Spreadsheets.Values.Get(st.Sheet, "Sheet1!A1:B3").Context(s.ctx).Do()
	if err != nil || !reflect.DeepEqual(values.Values, [][]any{{"Name", "Manager"}, {"Chief"}, {"Report", "Chief"}}) {
		return fmt.Errorf("values readback: %#v %v", values, err)
	}
	sheet, err := s.sheets.Spreadsheets.Get(st.Sheet).Context(s.ctx).Do()
	if err != nil || len(sheet.Sheets) != 2 || len(sheet.Sheets[1].Charts) != 1 {
		return fmt.Errorf("chart readback: %#v %v", sheet, err)
	}
	moved, err := s.transfer.Transfers.Get(st.Transfer).Context(s.ctx).Do()
	if err != nil || moved.OverallTransferStatusCode != "COMPLETED" {
		return fmt.Errorf("transfer readback: %#v %v", moved, err)
	}
	for _, path := range []string{"drive/files/" + st.File, "calendar/events/" + st.Event} {
		got, e := s.request(http.MethodGet, "_floci/fixtures/"+path, nil)
		if e != nil || got["ownerUserId"] != st.Destination {
			return fmt.Errorf("owner readback %s: %v %v", path, got, e)
		}
	}
	user, err := s.dir.Users.Get(st.Source).Context(s.ctx).Do()
	if err != nil || !user.Suspended {
		return fmt.Errorf("user readback: %#v %v", user, err)
	}
	// Exercise a fresh GCP SDK request after each restart. Queue durability
	// of the independent GCP emulator is outside Workspace acceptance.
	if _, err = s.ps.Projects.Topics.Publish("projects/e2e-project/topics/e2e-events", &pubsub.PublishRequest{Messages: []*pubsub.PubsubMessage{{Data: "ZTJl"}}}).Context(s.ctx).Do(); err != nil {
		return err
	}
	pulled, err := s.ps.Projects.Subscriptions.Pull("projects/e2e-project/subscriptions/e2e-events", &pubsub.PullRequest{MaxMessages: 1, ReturnImmediately: true}).Context(s.ctx).Do()
	if err != nil || len(pulled.ReceivedMessages) != 1 || pulled.ReceivedMessages[0].Message.Data != "ZTJl" {
		return fmt.Errorf("GCP SDK readback: %#v %v", pulled, err)
	}
	_, err = s.ps.Projects.Subscriptions.Acknowledge("projects/e2e-project/subscriptions/e2e-events", &pubsub.AcknowledgeRequest{AckIds: []string{pulled.ReceivedMessages[0].AckId}}).Context(s.ctx).Do()
	return err
}
func (s *scenario) queue() error {
	if _, err := s.dir.Groups.Insert(&directory.Group{Email: replayEmail, Name: "E2E Replay"}).Context(s.ctx).Do(); err != nil {
		return err
	}
	return s.snapshot()
}
func (s *scenario) finish() error {
	st, err := load()
	if err != nil {
		return err
	}
	if err = s.rep.Channels.Stop(st.Channel).Context(s.ctx).Do(); err != nil {
		return err
	}
	if err = s.dir.Groups.Delete(st.Group).Context(s.ctx).Do(); err != nil {
		return err
	}
	_, err = s.dir.Groups.Get(st.Group).Context(s.ctx).Do()
	return code(err, 404)
}
