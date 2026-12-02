// cloud-identity-parity-probe records bounded Cloud Identity v1 group contracts.
// Live writes target only three uniquely named groups created by this run.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/misfitdev/floci-gws/internal/probegroup"

	"golang.org/x/oauth2"
	directory "google.golang.org/api/admin/directory/v1"
	ci "google.golang.org/api/cloudidentity/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

const discussion = "cloudidentity.googleapis.com/groups.discussion_forum"
const security = "cloudidentity.googleapis.com/groups.security"

type configuration struct {
	mode, endpoint, domain, customer, quotaProject, prefix, output string
}
type wire struct {
	Method string              `json:"method"`
	Path   string              `json:"path"`
	Query  map[string][]string `json:"query,omitempty"`
	Body   any                 `json:"body,omitempty"`
}
type trace struct {
	Case     string `json:"case"`
	Request  wire   `json:"request"`
	Status   int    `json:"status"`
	Response any    `json:"response"`
	Terminal any    `json:"terminal,omitempty"`
}
type capture struct {
	base    http.RoundTripper
	config  configuration
	allowed map[string]string
	last    trace
}

func (t *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	t.last = trace{}
	if t.config.mode == "live" && (r.URL.Scheme != "https" || r.URL.Host != "cloudidentity.googleapis.com") {
		return nil, errors.New("live probe refused a non-Cloud-Identity endpoint")
	}
	var raw []byte
	if r.Body != nil {
		var err error
		raw, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
	}
	var body any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
	}
	var before []byte
	if t.config.mode == "local" && r.Method != http.MethodGet && r.Method != http.MethodHead {
		var err error
		before, err = t.state(r.Context())
		if err != nil {
			return nil, err
		}
	}
	if t.config.mode == "live" && r.Method != http.MethodGet {
		path := strings.TrimPrefix(r.URL.Path, "/v1/")
		allowed := false
		if r.Method == http.MethodPost && path == "groups" {
			var group ci.Group
			if err := json.Unmarshal(raw, &group); err != nil {
				return nil, err
			}
			allowed = group.Parent == "customers/"+t.config.customer && group.GroupKey != nil && group.GroupKey.Namespace == "" && strings.HasPrefix(group.GroupKey.Id, t.config.prefix+"-") && strings.HasSuffix(group.GroupKey.Id, "@"+t.config.domain) && strings.HasPrefix(group.DisplayName, t.config.prefix+"-")
		} else {
			parts := strings.Split(path, "/")
			if len(parts) >= 2 {
				_, allowed = t.allowed[strings.Join(parts[:2], "/")]
			}
			if r.Method == http.MethodPatch {
				fields, objectBody := body.(map[string]any)
				if !objectBody {
					allowed = false
				} else if name, present := fields["displayName"]; present {
					text, valid := name.(string)
					allowed = allowed && valid && strings.HasPrefix(text, t.config.prefix+"-")
				} else {
					for _, mask := range strings.Split(r.URL.Query().Get("updateMask"), ",") {
						if mask == "display_name" || mask == "displayName" {
							allowed = false
						}
					}
				}
			}
			if r.Method == http.MethodPost && strings.HasSuffix(path, "/memberships") {
				var membership ci.Membership
				if err := json.Unmarshal(raw, &membership); err != nil {
					return nil, err
				}
				found := false
				if membership.PreferredMemberKey != nil {
					for _, email := range t.allowed {
						found = found || email == membership.PreferredMemberKey.Id
					}
				}
				allowed = allowed && found
			}
		}
		if !allowed {
			return nil, errors.New("live mutation guard refused a resource outside this run")
		}
	}
	if t.config.quotaProject != "" {
		r.Header.Set("X-Goog-User-Project", t.config.quotaProject)
	}
	response, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	query := r.URL.Query()
	delete(query, "alt")
	delete(query, "prettyPrint")
	t.last = trace{Request: wire{r.Method, r.URL.Path, query, body}, Status: response.StatusCode}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	var value any
	if len(data) > 0 {
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
	}
	t.last.Response = value
	object, _ := value.(map[string]any)
	terminalRejection := object["done"] == true && object["error"] != nil
	if before != nil && (response.StatusCode >= 400 || terminalRejection) {
		after, err := t.state(r.Context())
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(before, after) {
			return nil, errors.New("rejected mutation changed complete emulator state")
		}
	}
	return response, nil
}

func (t *capture) state(ctx context.Context) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(t.config.endpoint, "/")+"/_floci/state", nil)
	if err != nil {
		return nil, err
	}
	response, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, fmt.Errorf("state export HTTP %d", response.StatusCode)
	}
	return io.ReadAll(response.Body)
}

func main() {
	var c configuration
	flag.StringVar(&c.mode, "mode", "local", "local or live; live requires explicit domain/customer/quota-project/prefix")
	flag.StringVar(&c.endpoint, "endpoint", "http://127.0.0.1:4590/", "local emulator endpoint")
	flag.StringVar(&c.domain, "domain", "example.test", "fixture domain")
	flag.StringVar(&c.customer, "customer", "", "live Workspace customer ID")
	flag.StringVar(&c.quotaProject, "quota-project", "", "live API consumer project")
	flag.StringVar(&c.prefix, "prefix", "", "live fixture prefix beginning floci-gcp-; unique suffix is added")
	flag.StringVar(&c.output, "output", "", "normalized JSONL output file")
	flag.Parse()
	if err := run(c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(c configuration) (runErr error) {
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, 12*time.Minute)
	defer cancel()
	if c.mode != "local" && c.mode != "live" {
		return errors.New("mode must be local or live")
	}
	base := http.DefaultTransport
	if c.mode == "live" {
		if c.customer == "" || c.quotaProject == "" || c.domain == "example.test" || !strings.HasPrefix(c.prefix, "floci-gcp-") || strings.ContainsAny(c.prefix, "@/ ") {
			return errors.New("live mode requires explicit customer, quota-project, domain and floci-gcp- prefix")
		}
		cmd := exec.CommandContext(ctx, "gcloud", "auth", "print-access-token")
		token, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("gcloud access token: %w", err)
		}
		base = &oauth2.Transport{Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: strings.TrimSpace(string(token))}), Base: base}
		c.endpoint = "https://cloudidentity.googleapis.com/"
	}
	c.prefix += fmt.Sprintf("-%d", time.Now().UnixNano())
	transport := &capture{base: base, config: c, allowed: map[string]string{}}
	client := &http.Client{Timeout: 30 * time.Second, Transport: transport}
	opts := []option.ClientOption{option.WithEndpoint(c.endpoint), option.WithHTTPClient(client)}
	api, err := ci.NewService(ctx, opts...)
	if err != nil {
		return err
	}
	dir, err := directory.NewService(ctx, opts...)
	if err != nil {
		return err
	}
	var writer io.Writer = os.Stdout
	if c.output != "" {
		file, err := os.OpenFile(c.output, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer func() { runErr = errors.Join(runErr, file.Close()) }()
		writer = file
	}
	encoder := json.NewEncoder(writer)
	replacements := []string{c.prefix, "floci-gcp-parity-TEST", c.domain, "example.test"}
	ids := map[string]string{}
	if c.customer != "" {
		replacements = append(replacements, c.customer, "C-example.test")
	}
	var groups []*ci.Group
	var postCleanup func(*ci.Group) error
	// Cleanup uses a fresh deadline even if the main probe times out. Track
	// resource names before testing mutations, and verify the prefix before delete.
	defer func() {
		cleanupOne := func(cleanupCtx context.Context, group *ci.Group) {
			var cleanupErr error
			// An unconfirmed create can become visible late. Look it up until
			// three quarters of this fixture's budget, leaving time to delete
			// a group found on the last lookup.
			lookupCtx := cleanupCtx
			if deadline, ok := cleanupCtx.Deadline(); ok {
				var cancel context.CancelFunc
				lookupCtx, cancel = context.WithDeadline(cleanupCtx, deadline.Add(-time.Until(deadline)/4))
				defer cancel()
			}
			for group.Name == "" {
				lookup, err := api.Groups.Lookup().GroupKeyId(group.GroupKey.Id).Context(lookupCtx).Do()
				if err == nil {
					group.Name = lookup.Name
					transport.allowed[group.Name] = group.GroupKey.Id
					break
				}
				if waitErr := probegroup.Wait(lookupCtx, 2*time.Second); waitErr != nil {
					runErr = errors.Join(runErr, fmt.Errorf("cleanup unconfirmed %s, verify it manually: %w", group.GroupKey.Id, errors.Join(err, waitErr)))
					return
				}
			}
			deleteUncertain := false
			for attempt := 0; attempt < 20; attempt++ {
				current, err := api.Groups.Get(group.Name).Context(cleanupCtx).Do()
				if deleteUncertain && cloudIdentityAbsent(err, "Error(2017):", group.Name) {
					_, lookupErr := api.Groups.Lookup().GroupKeyId(group.GroupKey.Id).Context(cleanupCtx).Do()
					if !cloudIdentityAbsent(lookupErr, "Error(2028):", group.GroupKey.Id) {
						cleanupErr = fmt.Errorf("cannot confirm deletion by email %s: %v", group.GroupKey.Id, lookupErr)
						if err := probegroup.Wait(cleanupCtx, time.Second); err != nil {
							cleanupErr = errors.Join(cleanupErr, err)
							break
						}
						continue
					}
					cleanupErr = nil
					if postCleanup != nil {
						runErr = errors.Join(runErr, postCleanup(group))
					}
					break
				}
				if err != nil {
					cleanupErr = err
					if err := probegroup.Wait(cleanupCtx, time.Second); err != nil {
						cleanupErr = errors.Join(cleanupErr, err)
						break
					}
					continue
				}
				if current.Name != group.Name || current.GroupKey == nil || current.GroupKey.Id != group.GroupKey.Id ||
					!strings.HasPrefix(current.DisplayName, c.prefix+"-") {
					cleanupErr = errors.New("cleanup identity guard refused")
					break
				}
				if c.mode == "live" {
					op, err := api.Groups.Delete(group.Name).Context(cleanupCtx).Do()
					var status *googleapi.Error
					deleteUncertain = deleteUncertain || err != nil && (!errors.As(err, &status) || status.Code >= 500) || op != nil && (!op.Done || ambiguousStatus(op.Error))
					if err == nil {
						_, err = completed(op)
					}
					cleanupErr = err
				} else {
					cleanupErr = dir.Groups.Delete(strings.TrimPrefix(group.Name, "groups/")).Context(cleanupCtx).Do()
				}
				if cleanupErr == nil {
					if postCleanup != nil {
						runErr = errors.Join(runErr, postCleanup(group))
					}
					fmt.Fprintln(os.Stderr, "deleted disposable", strings.TrimPrefix(group.Name, "groups/"))
					break
				}
				if err := probegroup.Wait(cleanupCtx, 2*time.Second); err != nil {
					cleanupErr = errors.Join(cleanupErr, err)
					break
				}
			}
			if cleanupErr != nil {
				runErr = errors.Join(runErr, fmt.Errorf("cleanup %s (%s), verify it manually: %w", group.Name, group.GroupKey.Id, cleanupErr))
			}
		}
		// Each fixture gets its own budget, and confirmed groups go first, so a
		// slow fixture cannot starve the others.
		var unconfirmed []*ci.Group
		for i := len(groups) - 1; i >= 0; i-- {
			if groups[i].Name == "" {
				unconfirmed = append(unconfirmed, groups[i])
				continue
			}
			func() {
				ctx, cancel := context.WithTimeout(context.Background(), confirmedCleanup)
				defer cancel()
				cleanupOne(ctx, groups[i])
			}()
		}
		for _, group := range unconfirmed {
			func() {
				ctx, cancel := context.WithTimeout(context.Background(), unconfirmedCleanup)
				defer cancel()
				cleanupOne(ctx, group)
			}()
		}
	}()
	for _, label := range []string{"parent", "child", "regular"} {
		email := c.prefix + "-" + label + "@" + c.domain
		var group *ci.Group
		if c.mode == "live" {
			tracked, err := createLive(ctx, api, c, label, email)
			if tracked != nil {
				groups = append(groups, tracked)
			}
			if err != nil {
				return err
			}
			group = tracked
			// Creation can complete before the email lookup index converges.
			// Retry only this uniquely created fixture, never arbitrary resources.
			var lookup *ci.LookupGroupNameResponse
			for attempt := 0; attempt < 30; attempt++ {
				lookup, err = api.Groups.Lookup().GroupKeyId(email).Context(ctx).Do()
				if err == nil {
					break
				}
				var ae *googleapi.Error
				if !errors.As(err, &ae) || (ae.Code != 403 && ae.Code != 404) {
					break
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(2 * time.Second):
				}
			}
			if err != nil {
				return err
			}
			transport.allowed[lookup.Name] = email
			group.Name = lookup.Name
			group, err = api.Groups.Get(lookup.Name).Context(ctx).Do()
			if err != nil {
				return err
			}
		} else {
			created, err := dir.Groups.Insert(&directory.Group{Email: email, Name: c.prefix + "-" + label, Description: "Original"}).Context(ctx).Do()
			if err != nil {
				return err
			}
			group = &ci.Group{Name: "groups/" + created.Id, GroupKey: &ci.EntityKey{Id: email}}
			groups = append(groups, group)
		}
		replacements = append(replacements, group.Name, "groups/GROUP_"+strings.ToUpper(label))
		ids[strings.TrimPrefix(group.Name, "groups/")] = "GROUP_" + strings.ToUpper(label)
		transport.allowed[group.Name] = email
	}
	var normalize func(any) any
	normalize = func(raw any) any {
		switch value := raw.(type) {
		case string:
			if id, ok := ids[value]; ok {
				return id
			}
			return strings.NewReplacer(replacements...).Replace(value)
		case map[string]any:
			for key, item := range value {
				if key == "additionalGroupKeys" {
					keys, _ := item.([]any)
					modeled := []any{}
					for _, raw := range keys {
						entry, _ := raw.(map[string]any)
						email, _ := entry["id"].(string)
						if strings.HasSuffix(email, "@"+c.domain) {
							modeled = append(modeled, raw)
						}
					}
					value[key] = normalize(modeled)
					continue
				}
				if key == "createTime" || key == "updateTime" {
					value[key] = "TIMESTAMP"
					continue
				}
				if key == "name" {
					if name, ok := item.(string); ok && strings.Contains(name, "operations/") {
						value[key] = "operations/OPERATION"
						continue
					}
				}
				value[key] = normalize(item)
			}
		case []any:
			for i, item := range value {
				value[i] = normalize(item)
			}
		}
		return raw
	}
	record := func(name string, call func() error) error {
		transport.last = trace{}
		err := call()
		item := transport.last
		item.Case = name
		if item.Status == 0 {
			return fmt.Errorf("%s did not receive an HTTP response: %w", name, err)
		}
		var ae *googleapi.Error
		if errors.As(err, &ae) && err == ae {
			err = nil // The HTTP error is itself the recorded result.
		}
		data, marshalErr := json.Marshal(item)
		if marshalErr != nil {
			return marshalErr
		}
		var value any
		if decodeErr := json.Unmarshal(data, &value); decodeErr != nil {
			return errors.Join(err, decodeErr)
		}
		return errors.Join(err, encoder.Encode(normalize(value)))
	}
	recordOperation := func(name string, requireRejection bool, call func() (*ci.Operation, error)) error {
		return record(name, func() error {
			op, err := call()
			if err != nil {
				if requireRejection {
					var status *googleapi.Error
					if !errors.As(err, &status) || status.Code != http.StatusBadRequest {
						return fmt.Errorf("unexpected error for %s: %w", name, err)
					}
				}
				return err
			}
			if op == nil || !op.Done {
				return fmt.Errorf("%s did not return a terminal Cloud Identity operation", name)
			}
			transport.last.Terminal = op
			if requireRejection && op.Error == nil {
				return fmt.Errorf("%s unexpectedly succeeded", name)
			}
			return nil
		})
	}
	get := func(name, key string) error {
		return record(name, func() error { _, e := api.Groups.Get(key).Context(ctx).Do(); return e })
	}
	patch := func(name, target, mask string, body *ci.Group) error {
		return recordOperation(name, false, func() (*ci.Operation, error) {
			return api.Groups.Patch(target, body).UpdateMask(mask).Context(ctx).Do()
		})
	}
	parent, child, regular := groups[0], groups[1], groups[2]
	postCleanup = func(group *ci.Group) error {
		if group.Name != parent.Name {
			return nil
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := record("get.deleted", func() error {
			return waitForDeletedGroup(cleanupCtx, "Error(2017):", group.Name, func() error {
				_, err := api.Groups.Get(group.Name).Context(cleanupCtx).Do()
				return err
			})
		}); err != nil {
			return err
		}
		return record("lookup.deleted", func() error {
			return waitForDeletedGroup(cleanupCtx, "Error(2028):", group.GroupKey.Id, func() error {
				_, err := api.Groups.Lookup().GroupKeyId(group.GroupKey.Id).Context(cleanupCtx).Do()
				return err
			})
		})
	}
	for _, test := range []struct{ name, key, namespace string }{
		{"lookup.email", parent.GroupKey.Id, ""}, {"lookup.missing", c.prefix + "-absent@" + c.domain, ""}, {"lookup.empty", "", ""}, {"lookup.malformed", "not-an-email", ""}, {"lookup.resource_id", strings.TrimPrefix(parent.Name, "groups/"), ""}, {"lookup.namespace", parent.GroupKey.Id, "identitysources/local"},
	} {
		if err := record(test.name, func() error {
			_, e := api.Groups.Lookup().GroupKeyId(test.key).GroupKeyNamespace(test.namespace).Context(ctx).Do()
			return e
		}); err != nil {
			return err
		}
	}
	if err := get("get.initial", parent.Name); err != nil {
		return err
	}
	if err := get("get.missing", "groups/0"); err != nil {
		return err
	}
	if err := patch("patch.metadata", parent.Name, "display_name,description", &ci.Group{DisplayName: c.prefix + "-renamed", Description: "Updated"}); err != nil {
		return err
	}
	if err := get("get.metadata", parent.Name); err != nil {
		return err
	}
	for _, test := range []struct {
		name, mask string
		body       *ci.Group
	}{
		{"patch.no_mask", "", &ci.Group{Description: "Should not commit"}},
		{"patch.unknown_mask", "groupKey", &ci.Group{Description: "Should not commit"}},
		{"patch.camel_mask", "displayName", &ci.Group{DisplayName: c.prefix + "-camel"}},
		{"patch.mixed_mask", "description,groupKey", &ci.Group{Description: "Should not commit"}},
		{"patch.empty_labels", "labels", &ci.Group{ForceSendFields: []string{"Labels"}}},
		{"patch.nonempty_label", "labels", &ci.Group{Labels: map[string]string{discussion: "invalid"}}},
		{"patch.unknown_label", "labels", &ci.Group{Labels: map[string]string{discussion: "", "invalid.example/label": ""}}},
		{"patch.long_description", "description", &ci.Group{Description: strings.Repeat("x", 4097)}},
		{"patch.clear_description", "description", &ci.Group{}},
	} {
		if err := patch(test.name, parent.Name, test.mask, test.body); err != nil {
			return err
		}
		if err := get(test.name+".readback", parent.Name); err != nil {
			return err
		}
	}
	labels := map[string]string{discussion: "", security: ""}
	if err := func() error {
		if c.mode == "live" {
			op, e := api.Groups.Memberships.Create(parent.Name, &ci.Membership{PreferredMemberKey: &ci.EntityKey{Id: child.GroupKey.Id}, Roles: []*ci.MembershipRole{{Name: "MEMBER"}}}).Context(ctx).Do()
			if e == nil {
				_, e = completed(op)
			}
			return e
		}
		_, e := dir.Members.Insert(strings.TrimPrefix(parent.Name, "groups/"), &directory.Member{Email: child.GroupKey.Id, Type: "GROUP"}).Context(ctx).Do()
		return e
	}(); err != nil {
		return err
	}
	if err := patch("patch.security_nonnested_child", parent.Name, "labels", &ci.Group{Labels: labels}); err != nil {
		return err
	}
	if err := get("get.rejected_security", parent.Name); err != nil {
		return err
	}
	if err := patch("patch.security_child", child.Name, "labels", &ci.Group{Labels: labels}); err != nil {
		return err
	}
	if err := patch("patch.security_parent", parent.Name, "labels", &ci.Group{Labels: labels}); err != nil {
		return err
	}
	if err := get("get.security", parent.Name); err != nil {
		return err
	}
	if c.mode == "live" {
		if err := recordOperation("membership.reject_regular", true, func() (*ci.Operation, error) {
			return api.Groups.Memberships.Create(parent.Name, &ci.Membership{PreferredMemberKey: &ci.EntityKey{Id: regular.GroupKey.Id}, Roles: []*ci.MembershipRole{{Name: "MEMBER"}}}).Context(ctx).Do()
		}); err != nil {
			return err
		}
	} else if err := record("membership.reject_regular", func() error {
		_, err := dir.Members.Insert(strings.TrimPrefix(parent.Name, "groups/"), &directory.Member{Email: regular.GroupKey.Id, Type: "GROUP"}).Context(ctx).Do()
		var status *googleapi.Error
		if !errors.As(err, &status) || status.Code != http.StatusBadRequest {
			return fmt.Errorf("local membership rejection got %v", err)
		}
		return err
	}); err != nil {
		return err
	}
	if err := patch("patch.remove_security", parent.Name, "labels", &ci.Group{Labels: map[string]string{discussion: ""}}); err != nil {
		return err
	}
	if err := patch("patch.remove_discussion", parent.Name, "labels", &ci.Group{Labels: map[string]string{security: ""}}); err != nil {
		return err
	}
	if err := get("get.final", parent.Name); err != nil {
		return err
	}
	return nil
}

// createLive returns a fixture for cleanup whenever the create may have
// committed. Cleanup resolves it by email and deletes it only if its display
// name carries this run's prefix.
// Per-fixture cleanup budgets. Each request may take up to 30 seconds, so a
// confirmed group still has room to retry and confirm a delete.
var (
	confirmedCleanup   = 3 * time.Minute
	unconfirmedCleanup = 2 * time.Minute
)

func createLive(ctx context.Context, api *ci.Service, c configuration, label, email string) (*ci.Group, error) {
	op, err := api.Groups.Create(&ci.Group{Parent: "customers/" + c.customer, GroupKey: &ci.EntityKey{Id: email}, DisplayName: c.prefix + "-" + label, Description: "Original", Labels: map[string]string{discussion: ""}}).InitialGroupConfig("EMPTY").Context(ctx).Do()
	tracked := &ci.Group{GroupKey: &ci.EntityKey{Id: email}}
	if err != nil {
		if probegroup.CreateOutcomeUnknown(err) {
			return tracked, fmt.Errorf("create disposable %s (%s): outcome unknown, cleanup will look it up: %w", label, email, err)
		}
		return nil, fmt.Errorf("create disposable %s (%s): %w", label, email, err)
	}
	if _, err := completed(op); err != nil {
		if op != nil && op.Done && !ambiguousStatus(op.Error) {
			return nil, fmt.Errorf("create disposable %s (%s): %w", label, email, err)
		}
		return tracked, fmt.Errorf("create disposable %s (%s): outcome unknown, cleanup will look it up: %w", label, email, err)
	}
	return tracked, nil
}

// ambiguousStatus reports google.rpc codes that do not prove a mutation was
// rejected: UNKNOWN, DEADLINE_EXCEEDED, INTERNAL, and UNAVAILABLE.
func ambiguousStatus(status *ci.Status) bool {
	return status != nil && slices.Contains([]int64{2, 4, 13, 14}, status.Code)
}

func completed(op *ci.Operation) (*ci.Operation, error) {
	if op == nil || !op.Done {
		return op, errors.New("incomplete Cloud Identity operation; v1 discovery exposes no operation polling method")
	}
	if op.Error != nil {
		return op, fmt.Errorf("operation failed: code=%d message=%s", op.Error.Code, op.Error.Message)
	}
	return op, nil
}

func cloudIdentityAbsent(err error, prefix, resource string) bool {
	var status *googleapi.Error
	return errors.As(err, &status) && status.Code == http.StatusForbidden &&
		strings.HasPrefix(status.Message, prefix) && strings.Contains(status.Message, resource)
}

// Cloud Identity masks absent groups with method-specific forbidden responses.
// Preserve the observed API error in the trace and fail on unrelated errors.
func waitForDeletedGroup(ctx context.Context, errorPrefix, resource string, read func() error) error {
	var lastErr error
	for attempt := 0; attempt < 12; attempt++ {
		lastErr = read()
		var apiErr *googleapi.Error
		if cloudIdentityAbsent(lastErr, errorPrefix, resource) {
			return lastErr
		}
		if lastErr != nil && (!errors.As(lastErr, &apiErr) ||
			(apiErr.Code != http.StatusTooManyRequests && apiErr.Code < 500)) {
			return fmt.Errorf("unexpected response after deleting group %s: %v", resource, lastErr)
		}
		if attempt == 11 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("could not confirm group %s no longer resolves (last API error: %v)", resource, lastErr)
}
