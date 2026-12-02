// directory-parity-probe compares bounded group and membership cases against
// Directory v1. Live writes are confined to newly created floci-gcp-* groups.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/misfitdev/floci-gws/internal/probegroup"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

type trace struct {
	Case     string `json:"case"`
	Status   int    `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Message  string `json:"message,omitempty"`
	Response any    `json:"response,omitempty"`
}

type observedTransport struct {
	base   http.RoundTripper
	status int
}

func (t *observedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.status = 0
	response, err := t.base.RoundTrip(r)
	if response != nil {
		t.status = response.StatusCode
	}
	return response, err
}

func main() {
	mode := flag.String("mode", "local", "local or live")
	endpoint := flag.String("endpoint", "http://127.0.0.1:4590/", "local emulator origin")
	output := flag.String("output", "", "JSONL output file")
	flag.Parse()
	if err := run(*mode, *endpoint, *output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(mode, endpoint, output string) (runErr error) {
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, 5*time.Minute)
	defer cancel()
	domain := "example.test"
	var options func(context.Context) []option.ClientOption
	var cleanupDelay time.Duration
	transport := &observedTransport{base: http.DefaultTransport}
	client := &http.Client{Transport: transport, Timeout: 20 * time.Second}
	rawOrigin := strings.TrimRight(endpoint, "/")
	wait := func() error { return probegroup.Wait(ctx, cleanupDelay) }
	if mode == "live" {
		admin := os.Getenv("FLOCI_GWS_LIVE_ADMIN_EMAIL")
		_, domain, _ = strings.Cut(admin, "@")
		if admin == "" || domain == "" {
			return errors.New("FLOCI_GWS_LIVE_ADMIN_EMAIL is required")
		}
		key, err := os.ReadFile(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"))
		if err != nil {
			return err
		}
		cfg, err := google.JWTConfigFromJSON(key, directory.AdminDirectoryGroupScope)
		if err != nil {
			return err
		}
		cfg.Subject = admin
		options = func(ctx context.Context) []option.ClientOption {
			return []option.ClientOption{option.WithTokenSource(cfg.TokenSource(ctx))}
		}
		transport.base = &oauth2.Transport{Base: transport.base, Source: cfg.TokenSource(ctx)}
		rawOrigin = "https://admin.googleapis.com"
		cleanupDelay = 8 * time.Second
	} else if mode == "local" {
		options = func(context.Context) []option.ClientOption {
			return []option.ClientOption{option.WithEndpoint(strings.TrimRight(endpoint, "/") + "/"), option.WithoutAuthentication()}
		}
	} else {
		return errors.New("mode must be local or live")
	}
	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if mode == "local" {
		opts = append(opts, option.WithEndpoint(rawOrigin+"/"))
	}
	api, err := directory.NewService(ctx, opts...)
	if err != nil {
		return err
	}
	writer := os.Stdout
	if output != "" {
		writer, err = os.Create(output)
		if err != nil {
			return err
		}
		defer func() { runErr = errors.Join(runErr, writer.Close()) }()
	}
	encoder := json.NewEncoder(writer)
	prefix := "floci-gcp-parity-" + strings.ToLower(rand.Text())
	parentEmail, childEmail := prefix+"-parent@"+domain, prefix+"-child@"+domain
	replacements := []string{prefix, "floci-gcp-parity-TEST", domain, "example.test"}
	idNames := map[string]string{}
	type fixture struct {
		id        string
		addresses []string
	}
	var cleanupGroups []fixture
	defer func() {
		if len(cleanupGroups) == 0 {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cleanupAPI, err := directory.NewService(cleanupCtx, options(cleanupCtx)...)
		if err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("initialize disposable group cleanup: %w", err))
			return
		}
		for i := len(cleanupGroups) - 1; i >= 0; i-- {
			group := cleanupGroups[i]
			if err := probegroup.Delete(cleanupCtx, cleanupAPI, group.id, group.addresses, cleanupDelay); err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("disposable group %s cleanup failed: %w", group.addresses[0], err))
			}
		}
	}()
	var recordErr error
	defer func() { runErr = errors.Join(runErr, recordErr, ctx.Err()) }()
	record := func(name string, value any, err error) {
		result := trace{Case: name, Status: transport.status, Response: value}
		transport.status = 0
		if result.Status == 0 && err == nil {
			recordErr = errors.Join(recordErr, fmt.Errorf("%s: no HTTP response recorded", name))
		}
		if err != nil {
			result.Response = nil
			var ae *googleapi.Error
			if errors.As(err, &ae) {
				result.Status, result.Message = ae.Code, ae.Message
				if len(ae.Errors) > 0 {
					result.Reason = ae.Errors[0].Reason
				}
			} else {
				result.Message = err.Error()
				recordErr = errors.Join(recordErr, fmt.Errorf("%s: %w", name, err))
			}
		}
		raw, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			recordErr = errors.Join(recordErr, marshalErr)
			return
		}
		var data map[string]any
		if err := json.Unmarshal(raw, &data); err != nil {
			recordErr = errors.Join(recordErr, err)
			return
		}
		var normalize func(any) any
		normalize = func(v any) any {
			switch value := v.(type) {
			case string:
				value = strings.NewReplacer(replacements...).Replace(value)
				return regexp.MustCompile(`@[A-Za-z0-9.-]+`).ReplaceAllStringFunc(value, func(domain string) string {
					if domain == "@example.test" {
						return domain
					}
					return "@alias-domain.test"
				})
			case map[string]any:
				delete(value, "etag")
				for k, v := range value {
					if k == "id" {
						if id, ok := v.(string); ok && idNames[id] != "" {
							value[k] = idNames[id]
							continue
						}
					}
					value[k] = normalize(v)
				}
				return value
			case []any:
				for i, v := range value {
					value[i] = normalize(v)
				}
				return value
			default:
				return value
			}
		}
		if err := encoder.Encode(normalize(data)); err != nil {
			recordErr = errors.Join(recordErr, err)
		}
	}
	createFailed := func(address, name string, createErr error) error {
		if !probegroup.CreateOutcomeUnknown(createErr) {
			return probegroup.CreateError(address, createErr)
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cleanupAPI, err := directory.NewService(cleanupCtx, options(cleanupCtx)...)
		if err != nil {
			return errors.Join(probegroup.CreateError(address, createErr), err)
		}
		return probegroup.CreateFailed(cleanupCtx, cleanupAPI, address, name, cleanupDelay, createErr)
	}
	// A 2xx without an ID confirms nothing, so treat it as an unknown outcome.
	errNoID := errors.New("create response has no group ID")
	parent, err := api.Groups.Insert(&directory.Group{Email: parentEmail, Name: prefix + "-parent", Description: "Original"}).Context(ctx).Do()
	if err == nil && parent.Id == "" {
		err = errNoID
	}
	if err != nil {
		return createFailed(parentEmail, prefix+"-parent", err)
	}
	cleanupGroups = append(cleanupGroups, fixture{parent.Id, []string{parentEmail, prefix + "-renamed@" + domain}})
	idNames[parent.Id] = "GROUP_PARENT"
	record("group.create", parent, nil)
	if err := wait(); err != nil {
		return err
	}
	value, err := api.Groups.Insert(&directory.Group{Email: parentEmail, Name: prefix + "-duplicate"}).Context(ctx).Do()
	record("group.duplicate", value, err)
	value, err = api.Groups.Get(parent.Id).Context(ctx).Do()
	record("group.get", value, err)
	for _, test := range []struct {
		name string
		body map[string]any
	}{
		{"group.numeric_description", map[string]any{"description": 12}},
		{"group.invalid_external_ids", map[string]any{"externalIds": map[string]any{"not": "array"}}},
		{"group.unknown_field", map[string]any{"notAGroupField": "value"}},
	} {
		raw, err := json.Marshal(test.body)
		if err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPatch, rawOrigin+"/admin/directory/v1/groups/"+parent.Id, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return err
		}
		if response.StatusCode >= 400 {
			copy := *response
			copy.Body = io.NopCloser(bytes.NewReader(body))
			record(test.name, nil, googleapi.CheckResponse(&copy))
		} else {
			var data map[string]any
			if err := json.Unmarshal(body, &data); err != nil {
				return err
			}
			record(test.name, data, nil)
		}
		if err := wait(); err != nil {
			return err
		}
	}
	value, err = api.Groups.Patch(parent.Id, &directory.Group{Name: prefix + "-must-not-commit"}).Fields("notAGroupField").Context(ctx).Do()
	record("group.invalid_fields", value, err)
	value, err = api.Groups.Get(parent.Id).Fields("name").Context(ctx).Do()
	record("group.after_invalid_fields", value, err)
	value, err = api.Groups.Patch(parent.Id, &directory.Group{Name: "", ForceSendFields: []string{"Name"}}).Context(ctx).Do()
	record("group.empty_name", value, err)
	if err := wait(); err != nil {
		return err
	}
	value, err = api.Groups.Patch(parent.Id, &directory.Group{Name: prefix + "-parent", Description: "Updated"}).Context(ctx).Do()
	record("group.patch", value, err)
	if err := wait(); err != nil {
		return err
	}
	value, err = api.Groups.Patch(parent.Id, &directory.Group{NullFields: []string{"Description"}}).Context(ctx).Do()
	record("group.null_description", value, err)
	if err := wait(); err != nil {
		return err
	}
	value, err = api.Groups.Get(parent.Id).Fields("id,email").Context(ctx).Do()
	record("group.fields", value, err)
	child, err := api.Groups.Insert(&directory.Group{Email: childEmail, Name: prefix + "-child"}).Context(ctx).Do()
	if err == nil && child.Id == "" {
		err = errNoID
	}
	if err != nil {
		return createFailed(childEmail, prefix+"-child", err)
	}
	cleanupGroups = append(cleanupGroups, fixture{child.Id, []string{childEmail}})
	idNames[child.Id] = "GROUP_CHILD"
	record("child.create", child, nil)
	if err := wait(); err != nil {
		return err
	}
	member, err := api.Members.Insert(parent.Id, &directory.Member{Email: childEmail, Type: "GROUP", Role: "MEMBER"}).Context(ctx).Do()
	record("member.insert", member, err)
	if err != nil {
		return fmt.Errorf("establish parent membership: %w", err)
	}
	if err := wait(); err != nil {
		return err
	}
	member, err = api.Members.Get(parent.Id, childEmail).Context(ctx).Do()
	record("member.get", member, err)
	if err != nil {
		return fmt.Errorf("confirm parent membership: %w", err)
	}
	if member.Email != childEmail || member.Type != "GROUP" {
		return errors.New("parent membership readback has the wrong identity")
	}
	member, err = api.Members.Insert(parent.Id, &directory.Member{Email: childEmail, Type: "GROUP", Role: "MEMBER"}).Context(ctx).Do()
	record("member.duplicate", member, err)
	member, err = api.Members.Patch(parent.Id, childEmail, &directory.Member{Role: "INVALID"}).Context(ctx).Do()
	record("member.invalid_role", member, err)
	member, err = api.Members.Update(parent.Id, childEmail, &directory.Member{Role: "MANAGER", DeliverySettings: "INVALID"}).Context(ctx).Do()
	record("member.invalid_delivery", member, err)
	member, err = api.Members.Get(parent.Id, childEmail).Context(ctx).Do()
	record("member.after_rejected_updates", member, err)
	member, err = api.Members.Insert(parent.Id, &directory.Member{Email: parentEmail, Type: "GROUP"}).Context(ctx).Do()
	record("member.self_cycle", member, err)
	member, err = api.Members.Insert(child.Id, &directory.Member{Email: parentEmail, Type: "GROUP"}).Context(ctx).Do()
	record("member.reverse_cycle", member, err)
	err = api.Members.Delete(parent.Id, childEmail).Context(ctx).Do()
	record("member.delete", nil, err)
	if err != nil {
		return fmt.Errorf("delete parent membership: %w", err)
	}
	for {
		if err := wait(); err != nil {
			return err
		}
		_, err := api.Members.Get(parent.Id, childEmail).Context(ctx).Do()
		var status *googleapi.Error
		if errors.As(err, &status) && status.Code == http.StatusNotFound {
			break
		}
		if err != nil {
			return fmt.Errorf("confirm membership deletion: %w", err)
		}
		if cleanupDelay == 0 {
			return errors.New("deleted membership still resolves")
		}
	}
	err = api.Members.Delete(parent.Id, childEmail).Context(ctx).Do()
	record("member.delete_missing", nil, err)
	value, err = api.Groups.Patch(parent.Id, &directory.Group{Email: prefix + "-renamed@" + domain}).Context(ctx).Do()
	record("group.rename", value, err)
	if err := wait(); err != nil {
		return err
	}
	value, err = api.Groups.Get(parentEmail).Context(ctx).Do()
	record("group.old_email_alias", value, err)
	value, err = api.Groups.Get(prefix + "-missing@" + domain).Context(ctx).Do()
	record("group.missing", value, err)
	return nil
}
