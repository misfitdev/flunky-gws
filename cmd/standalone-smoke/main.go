// standalone-smoke exercises milestone 1 against a running floci-gws container.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	datatransfer "google.golang.org/api/admin/datatransfer/v1"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
)

type notice struct {
	channel, state, email string
	number                uint64
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("standalone Workspace workflow passed")
}

func run() (runErr error) {
	endpoint := os.Getenv("FLOCI_GWS_ENDPOINT")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4590/"
	}
	endpoint = strings.TrimRight(endpoint, "/") + "/"
	domain := os.Getenv("FLOCI_GWS_DOMAIN")
	if domain == "" {
		domain = "example.test"
	}
	callbackHost := os.Getenv("FLOCI_GWS_CALLBACK_HOST")
	if callbackHost == "" {
		callbackHost = "host.docker.internal"
	}
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	notices := make(chan notice, 64)
	callback := &http.Server{ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/hook" || r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			number, err := strconv.ParseUint(r.Header.Get("X-Goog-Message-Number"), 10, 64)
			if err != nil || number == 0 {
				http.Error(w, "invalid notice number", http.StatusBadRequest)
				return
			}
			var event struct {
				PrimaryEmail string
				Events       []*reports.ActivityEvents
			}
			err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&event)
			if err != nil && err != io.EOF {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			email := event.PrimaryEmail
			if email == "" {
				email = groupEventEmail(event.Events)
			}
			select {
			case notices <- notice{r.Header.Get("X-Goog-Channel-ID"), r.Header.Get("X-Goog-Resource-State"), email, number}:
				w.WriteHeader(http.StatusNoContent)
			default:
				http.Error(w, "receiver full", http.StatusServiceUnavailable)
			}
		})}
	go func() { _ = callback.Serve(listener) }()
	defer callback.Close()
	address := fmt.Sprintf("http://%s:%d/hook", callbackHost, listener.Addr().(*net.TCPAddr).Port)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 8 * time.Second}
	clients := []option.ClientOption{option.WithEndpoint(endpoint), option.WithHTTPClient(client)}
	dir, err := directory.NewService(ctx, clients...)
	if err != nil {
		return err
	}
	rep, err := reports.NewService(ctx, clients...)
	if err != nil {
		return err
	}
	transfer, err := datatransfer.NewService(ctx, clients...)
	if err != nil {
		return err
	}
	settings, err := groupssettings.NewService(ctx, option.WithEndpoint(endpoint+"groups/v1/groups/"), option.WithHTTPClient(client))
	if err != nil {
		return err
	}
	cleanup := func(label string, remove func(context.Context) error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := remove(ctx); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("cleanup %s: %w", label, err))
		}
	}
	stamp := fmt.Sprintf("%d", time.Now().UnixNano())
	groupChannelID := "standalone-group-" + stamp
	groupChannel, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: groupChannelID, Address: address, Type: "web_hook", Token: "standalone", Payload: true}).EventName("CREATE_GROUP").Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("group watch: %w", err)
	}
	defer cleanup("groupChannel", func(ctx context.Context) error { return rep.Channels.Stop(groupChannel).Context(ctx).Do() })
	if _, err := waitNotice(ctx, notices, groupChannelID, "sync", "", 0); err != nil {
		return err
	}
	groupEmail := "floci-gcp-standalone-" + stamp + "@" + domain
	group, err := dir.Groups.Insert(&directory.Group{Email: groupEmail, Name: "floci-gcp-standalone"}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("group create: %w", err)
	}
	groupDeleted := false
	defer func() {
		if !groupDeleted {
			cleanup("group", func(ctx context.Context) error { return dir.Groups.Delete(group.Id).Context(ctx).Do() })
		}
	}()
	if _, err := waitNotice(ctx, notices, groupChannelID, "CREATE_GROUP", groupEmail, 0); err != nil {
		return err
	}
	if got, err := dir.Groups.Get(group.Id).Context(ctx).Do(); err != nil || got.Email != groupEmail {
		return fmt.Errorf("group get: %v, %v", got, err)
	}
	foundGroup, err := listHasGroup(ctx, dir, group.Id)
	if err != nil || !foundGroup {
		return fmt.Errorf("group list missed %s: %v", group.Id, err)
	}
	if _, err := dir.Groups.Patch(group.Id, &directory.Group{Description: "standalone workflow"}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("group patch: %w", err)
	}
	if got, err := dir.Groups.Get(group.Id).Context(ctx).Do(); err != nil || got.Description != "standalone workflow" {
		return fmt.Errorf("group patch readback: %v, %v", got, err)
	}
	if _, err := dir.Groups.Update(group.Id, &directory.Group{Email: groupEmail, Name: "floci-gcp-standalone-updated"}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("group update: %w", err)
	}
	if got, err := dir.Groups.Get(group.Id).Context(ctx).Do(); err != nil || got.Name != "floci-gcp-standalone-updated" {
		return fmt.Errorf("group update readback: %v, %v", got, err)
	}
	if _, err := settings.Groups.Patch(groupEmail, &groupssettings.Groups{EnableCollaborativeInbox: "true"}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("group settings: %w", err)
	}
	if got, err := settings.Groups.Get(groupEmail).Context(ctx).Do(); err != nil || got.EnableCollaborativeInbox != "true" {
		return fmt.Errorf("group settings readback: %v, %v", got, err)
	}
	sourceEmail := "source-" + stamp + "@" + domain
	destEmail := "destination-" + stamp + "@" + domain
	userChannelID := "standalone-user-" + stamp
	userChannel, err := dir.Users.Watch(&directory.Channel{Id: userChannelID, Address: address, Type: "web_hook", Payload: true}).Event("add").Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("user watch: %w", err)
	}
	defer cleanup("userChannel", func(ctx context.Context) error { return dir.Channels.Stop(userChannel).Context(ctx).Do() })
	if _, err := waitNotice(ctx, notices, userChannelID, "sync", "", 0); err != nil {
		return err
	}
	source, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: sourceEmail, Name: &directory.UserName{GivenName: "Source", FamilyName: "User"}}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("source user create: %w", err)
	}
	sourceDeleted := false
	defer func() {
		if !sourceDeleted {
			cleanup("source", func(ctx context.Context) error { return dir.Users.Delete(source.Id).Context(ctx).Do() })
		}
	}()
	if _, err := waitNotice(ctx, notices, userChannelID, "add", sourceEmail, 0); err != nil {
		return err
	}
	destination, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: destEmail, Name: &directory.UserName{GivenName: "Destination", FamilyName: "User"}}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("destination user create: %w", err)
	}
	defer cleanup("destination", func(ctx context.Context) error { return dir.Users.Delete(destination.Id).Context(ctx).Do() })
	if _, err := waitNotice(ctx, notices, userChannelID, "add", destEmail, 0); err != nil {
		return err
	}
	if got, err := dir.Users.Get(source.Id).Context(ctx).Do(); err != nil || got.PrimaryEmail != sourceEmail {
		return fmt.Errorf("user get: %v, %v", got, err)
	}
	foundSource, foundDestination := false, false
	if err := dir.Users.List().Customer("my_customer").Pages(ctx, func(page *directory.Users) error {
		foundSource = foundSource || hasUser(page.Users, source.Id)
		foundDestination = foundDestination || hasUser(page.Users, destination.Id)
		return nil
	}); err != nil || !foundSource || !foundDestination {
		return fmt.Errorf("user list failed fixture readback: %v", err)
	}
	if _, err := dir.Users.Patch(source.Id, &directory.User{RecoveryEmail: "recovery@external.test"}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("user patch: %w", err)
	}
	if got, err := dir.Users.Get(source.Id).Context(ctx).Do(); err != nil || got.RecoveryEmail != "recovery@external.test" {
		return fmt.Errorf("user patch readback: %v, %v", got, err)
	}
	if _, err := dir.Users.Update(source.Id, &directory.User{PrimaryEmail: sourceEmail, Name: &directory.UserName{GivenName: "Source", FamilyName: "Updated"}}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("user update: %w", err)
	}
	if got, err := dir.Users.Get(source.Id).Context(ctx).Do(); err != nil || got.Name == nil || got.Name.FamilyName != "Updated" {
		return fmt.Errorf("user update readback: %v, %v", got, err)
	}
	member, err := dir.Members.Insert(group.Id, &directory.Member{Email: destEmail, Role: "MEMBER"}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("member insert: %w", err)
	}
	if got, err := dir.Members.Get(group.Id, member.Id).Context(ctx).Do(); err != nil || got.Role != "MEMBER" {
		return fmt.Errorf("member get: %v, %v", got, err)
	}
	if _, err := dir.Members.Patch(group.Id, member.Id, &directory.Member{Role: "OWNER"}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("member role patch: %w", err)
	}
	if members, err := dir.Members.List(group.Id).Context(ctx).Do(); err != nil || len(members.Members) != 1 || members.Members[0].Role != "OWNER" {
		return fmt.Errorf("member list: %v, %v", members, err)
	}
	if updated, err := dir.Members.Update(group.Id, member.Id, &directory.Member{Role: "MANAGER"}).Context(ctx).Do(); err != nil || updated.Role != "MANAGER" {
		return fmt.Errorf("member update: %v, %v", updated, err)
	}
	if err := dir.Members.Delete(group.Id, member.Id).Context(ctx).Do(); err != nil {
		return fmt.Errorf("member delete: %w", err)
	}
	if _, err := dir.Members.Get(group.Id, member.Id).Context(ctx).Do(); !isMissing(err) {
		return fmt.Errorf("deleted member readback expected 404, got %v", err)
	}
	driveURL := endpoint + "_floci/fixtures/drive/files"
	calendarURL := endpoint + "_floci/fixtures/calendar/events"
	file, err := fixture(ctx, http.MethodPost, driveURL, map[string]any{"ownerUserId": source.Id, "shared": true})
	if err != nil {
		return err
	}
	fileID, _ := file["id"].(string)
	if fileID == "" {
		return errors.New("Drive fixture did not return an ID")
	}
	defer cleanup("Drive fixture", func(ctx context.Context) error {
		_, err := fixture(ctx, http.MethodDelete, driveURL+"/"+fileID, nil)
		return err
	})
	event, err := fixture(ctx, http.MethodPost, calendarURL, map[string]any{
		"ownerUserId": source.Id, "startTime": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		"private": false, "primaryCalendar": true, "hasGuestOrResource": true,
	})
	if err != nil {
		return err
	}
	eventID, _ := event["id"].(string)
	if eventID == "" {
		return errors.New("Calendar fixture did not return an ID")
	}
	defer cleanup("Calendar fixture", func(ctx context.Context) error {
		_, err := fixture(ctx, http.MethodDelete, calendarURL+"/"+eventID, nil)
		return err
	})
	created, err := transfer.Transfers.Insert(&datatransfer.DataTransfer{
		OldOwnerUserId: source.Id, NewOwnerUserId: destination.Id,
		ApplicationDataTransfers: []*datatransfer.ApplicationDataTransfer{{ApplicationId: 55656082996}, {ApplicationId: 435070579839}},
	}).Context(ctx).Do()
	if err != nil || created.OverallTransferStatusCode != "COMPLETED" {
		return fmt.Errorf("data transfer: %v, %v", created, err)
	}
	if got, err := transfer.Transfers.Get(created.Id).Context(ctx).Do(); err != nil || got.OverallTransferStatusCode != "COMPLETED" {
		return fmt.Errorf("data transfer status: %v, %v", got, err)
	}
	for _, item := range []struct {
		base string
		data map[string]any
	}{{driveURL, file}, {calendarURL, event}} {
		id, ok := item.data["id"].(string)
		if !ok || id == "" {
			return fmt.Errorf("fixture %s did not return an ID", item.base)
		}
		got, err := fixture(ctx, http.MethodGet, item.base+"/"+id, nil)
		if err != nil || got["ownerUserId"] != destination.Id {
			return fmt.Errorf("ownership readback: %v, %v", got, err)
		}
	}
	updateChannelID := "standalone-update-" + stamp
	updateChannel, err := dir.Users.Watch(&directory.Channel{Id: updateChannelID, Address: address, Type: "web_hook", Payload: true}).Event("update").Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("user update watch: %w", err)
	}
	defer cleanup("updateChannel", func(ctx context.Context) error { return dir.Channels.Stop(updateChannel).Context(ctx).Do() })
	if _, err := waitNotice(ctx, notices, updateChannelID, "sync", "", 0); err != nil {
		return err
	}
	if _, err := dir.Users.Patch(source.Id, &directory.User{Archived: true}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("archive user: %w", err)
	}
	archiveNumber, err := waitNotice(ctx, notices, updateChannelID, "update", sourceEmail, 0)
	if err != nil {
		return err
	}
	if _, err := dir.Users.Patch(source.Id, &directory.User{Suspended: true}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("suspend user: %w", err)
	}
	if _, err := waitNotice(ctx, notices, updateChannelID, "update", sourceEmail, archiveNumber); err != nil {
		return err
	}
	if err := dir.Users.Delete(source.Id).Context(ctx).Do(); err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	sourceDeleted = true
	for _, item := range []struct {
		base string
		data map[string]any
	}{{driveURL, file}, {calendarURL, event}} {
		id, ok := item.data["id"].(string)
		if !ok || id == "" {
			return fmt.Errorf("fixture %s did not return an ID", item.base)
		}
		got, err := fixture(ctx, http.MethodGet, item.base+"/"+id, nil)
		if err != nil || got["ownerUserId"] != destination.Id {
			return fmt.Errorf("ownership after source deletion: %v, %v", got, err)
		}
	}
	if err := dir.Users.Undelete(source.Id, &directory.UserUndelete{OrgUnitPath: "/"}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("restore user: %w", err)
	}
	sourceDeleted = false
	if got, err := dir.Users.Get(source.Id).Context(ctx).Do(); err != nil || !got.Archived || !got.Suspended {
		return fmt.Errorf("restored user readback: %v, %v", got, err)
	}
	if err := dir.Groups.Delete(group.Id).Context(ctx).Do(); err != nil {
		return fmt.Errorf("delete group: %w", err)
	}
	groupDeleted = true
	if _, err := dir.Groups.Get(group.Id).Context(ctx).Do(); !isMissing(err) {
		return fmt.Errorf("deleted group readback expected 404, got %v", err)
	}
	if found, err := listHasGroup(ctx, dir, group.Id); err != nil || found {
		return fmt.Errorf("deleted group list readback found=%t: %v", found, err)
	}
	matchedActivity := false
	if err := rep.Activities.List("all", "admin").EventName("UPDATE_GROUP_MEMBER").
		Filters("GROUP_EMAIL=="+groupEmail).Pages(ctx, func(page *reports.Activities) error {
		for _, activity := range page.Items {
			if activity != nil && groupEventEmail(activity.Events) == groupEmail {
				matchedActivity = true
			}
		}
		return nil
	}); err != nil || !matchedActivity {
		return fmt.Errorf("member activity for %s not found: %v", groupEmail, err)
	}
	return nil
}

func isMissing(err error) bool {
	var response *googleapi.Error
	return errors.As(err, &response) && response.Code == http.StatusNotFound
}

func groupEventEmail(events []*reports.ActivityEvents) string {
	for _, event := range events {
		if event == nil {
			continue
		}
		for _, parameter := range event.Parameters {
			if parameter != nil && parameter.Name == "GROUP_EMAIL" {
				return parameter.Value
			}
		}
	}
	return ""
}

func waitNotice(ctx context.Context, notices <-chan notice, channel, state, email string, after uint64) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		select {
		case got := <-notices:
			if got.channel == channel && got.state == state && got.number > after && (email == "" || got.email == email) {
				return got.number, nil
			}
		case <-ctx.Done():
			return 0, fmt.Errorf("waiting for %s notice on %s: %w", state, channel, ctx.Err())
		}
	}
}

func fixture(ctx context.Context, method, url string, payload map[string]any) (map[string]any, error) {
	var body []byte
	var err error
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if method == http.MethodDelete && (resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound) {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fixture %s %s returned %s", method, url, resp.Status)
	}
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

func listHasGroup(ctx context.Context, dir *directory.Service, id string) (bool, error) {
	found := false
	err := dir.Groups.List().Customer("my_customer").Pages(ctx, func(page *directory.Groups) error {
		for _, group := range page.Groups {
			if group != nil && group.Id == id {
				found = true
			}
		}
		return nil
	})
	return found, err
}

func hasUser(users []*directory.User, id string) bool {
	for _, user := range users {
		if user != nil && user.Id == id {
			return true
		}
	}
	return false
}
