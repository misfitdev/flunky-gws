// standalone-smoke exercises milestone 1 against a running floci-gws container.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	datatransfer "google.golang.org/api/admin/datatransfer/v1"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
)

type notice struct{ channel, state string }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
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
	callback := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case notices <- notice{r.Header.Get("X-Goog-Channel-ID"), r.Header.Get("X-Goog-Resource-State")}:
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = callback.Serve(listener) }()
	defer callback.Close()
	address := fmt.Sprintf("http://%s:%d/hook", callbackHost, listener.Addr().(*net.TCPAddr).Port)
	ctx := context.Background()
	clients := []option.ClientOption{option.WithEndpoint(endpoint), option.WithoutAuthentication()}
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
	settings, err := groupssettings.NewService(ctx, option.WithEndpoint(endpoint+"groups/v1/groups/"), option.WithoutAuthentication())
	if err != nil {
		return err
	}
	stamp := fmt.Sprintf("%d", time.Now().UnixNano())
	groupChannelID := "standalone-group-" + stamp
	groupChannel, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: groupChannelID, Address: address, Type: "web_hook", Token: "standalone"}).EventName("CREATE_GROUP").Do()
	if err != nil {
		return fmt.Errorf("group watch: %w", err)
	}
	defer rep.Channels.Stop(groupChannel).Do()
	if err := waitNotice(notices, groupChannelID, "sync"); err != nil {
		return err
	}
	groupEmail := "floci-gcp-standalone-" + stamp + "@" + domain
	group, err := dir.Groups.Insert(&directory.Group{Email: groupEmail, Name: "floci-gcp-standalone"}).Do()
	if err != nil {
		return fmt.Errorf("group create: %w", err)
	}
	defer dir.Groups.Delete(group.Id).Do()
	if err := waitNotice(notices, groupChannelID, "CREATE_GROUP"); err != nil {
		return err
	}
	if got, err := dir.Groups.Get(group.Id).Do(); err != nil || got.Email != groupEmail {
		return fmt.Errorf("group get: %v, %v", got, err)
	}
	if groups, err := dir.Groups.List().Customer("my_customer").Do(); err != nil || !hasGroup(groups.Groups, group.Id) {
		return fmt.Errorf("group list: %v, %v", groups, err)
	}
	if _, err := dir.Groups.Patch(group.Id, &directory.Group{Description: "standalone workflow"}).Do(); err != nil {
		return fmt.Errorf("group patch: %w", err)
	}
	if _, err := dir.Groups.Update(group.Id, &directory.Group{Email: groupEmail, Name: "floci-gcp-standalone-updated"}).Do(); err != nil {
		return fmt.Errorf("group update: %w", err)
	}
	if _, err := settings.Groups.Patch(groupEmail, &groupssettings.Groups{EnableCollaborativeInbox: "true"}).Do(); err != nil {
		return fmt.Errorf("group settings: %w", err)
	}
	if got, err := settings.Groups.Get(groupEmail).Do(); err != nil || got.EnableCollaborativeInbox != "true" {
		return fmt.Errorf("group settings readback: %v, %v", got, err)
	}
	sourceEmail := "source-" + stamp + "@" + domain
	destEmail := "destination-" + stamp + "@" + domain
	userChannelID := "standalone-user-" + stamp
	userChannel, err := dir.Users.Watch(&directory.Channel{Id: userChannelID, Address: address, Type: "web_hook"}).Event("add").Do()
	if err != nil {
		return fmt.Errorf("user watch: %w", err)
	}
	defer dir.Channels.Stop(userChannel).Do()
	if err := waitNotice(notices, userChannelID, "sync"); err != nil {
		return err
	}
	source, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: sourceEmail, Name: &directory.UserName{GivenName: "Source", FamilyName: "User"}}).Do()
	if err != nil {
		return fmt.Errorf("source user create: %w", err)
	}
	if err := waitNotice(notices, userChannelID, "add"); err != nil {
		return err
	}
	destination, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: destEmail, Name: &directory.UserName{GivenName: "Destination", FamilyName: "User"}}).Do()
	if err != nil {
		return fmt.Errorf("destination user create: %w", err)
	}
	if err := waitNotice(notices, userChannelID, "add"); err != nil {
		return err
	}
	if got, err := dir.Users.Get(source.Id).Do(); err != nil || got.PrimaryEmail != sourceEmail {
		return fmt.Errorf("user get: %v, %v", got, err)
	}
	if users, err := dir.Users.List().Customer("my_customer").Do(); err != nil || !hasUser(users.Users, source.Id) || !hasUser(users.Users, destination.Id) {
		return fmt.Errorf("user list: %v, %v", users, err)
	}
	if _, err := dir.Users.Patch(source.Id, &directory.User{RecoveryEmail: "recovery@external.test"}).Do(); err != nil {
		return fmt.Errorf("user patch: %w", err)
	}
	if _, err := dir.Users.Update(source.Id, &directory.User{PrimaryEmail: sourceEmail, Name: &directory.UserName{GivenName: "Source", FamilyName: "Updated"}}).Do(); err != nil {
		return fmt.Errorf("user update: %w", err)
	}
	member, err := dir.Members.Insert(group.Id, &directory.Member{Email: destEmail, Role: "MEMBER"}).Do()
	if err != nil {
		return fmt.Errorf("member insert: %w", err)
	}
	if got, err := dir.Members.Get(group.Id, member.Id).Do(); err != nil || got.Role != "MEMBER" {
		return fmt.Errorf("member get: %v, %v", got, err)
	}
	if _, err := dir.Members.Patch(group.Id, member.Id, &directory.Member{Role: "OWNER"}).Do(); err != nil {
		return fmt.Errorf("member role patch: %w", err)
	}
	if members, err := dir.Members.List(group.Id).Do(); err != nil || len(members.Members) != 1 || members.Members[0].Role != "OWNER" {
		return fmt.Errorf("member list: %v, %v", members, err)
	}
	if updated, err := dir.Members.Update(group.Id, member.Id, &directory.Member{Role: "MANAGER"}).Do(); err != nil || updated.Role != "MANAGER" {
		return fmt.Errorf("member update: %v, %v", updated, err)
	}
	if err := dir.Members.Delete(group.Id, member.Id).Do(); err != nil {
		return fmt.Errorf("member delete: %w", err)
	}
	driveURL := endpoint + "_floci/fixtures/drive/files"
	calendarURL := endpoint + "_floci/fixtures/calendar/events"
	file, err := fixture(http.MethodPost, driveURL, map[string]any{"ownerUserId": source.Id, "shared": true})
	if err != nil {
		return err
	}
	event, err := fixture(http.MethodPost, calendarURL, map[string]any{
		"ownerUserId": source.Id, "startTime": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		"private": false, "primaryCalendar": true, "hasGuestOrResource": true,
	})
	if err != nil {
		return err
	}
	created, err := transfer.Transfers.Insert(&datatransfer.DataTransfer{
		OldOwnerUserId: source.Id, NewOwnerUserId: destination.Id,
		ApplicationDataTransfers: []*datatransfer.ApplicationDataTransfer{{ApplicationId: 55656082996}, {ApplicationId: 435070579839}},
	}).Do()
	if err != nil || created.OverallTransferStatusCode != "COMPLETED" {
		return fmt.Errorf("data transfer: %v, %v", created, err)
	}
	if got, err := transfer.Transfers.Get(created.Id).Do(); err != nil || got.OverallTransferStatusCode != "COMPLETED" {
		return fmt.Errorf("data transfer status: %v, %v", got, err)
	}
	for _, item := range []struct {
		base string
		data map[string]any
	}{{driveURL, file}, {calendarURL, event}} {
		got, err := fixture(http.MethodGet, item.base+"/"+item.data["id"].(string), nil)
		if err != nil || got["ownerUserId"] != destination.Id {
			return fmt.Errorf("ownership readback: %v, %v", got, err)
		}
	}
	updateChannelID := "standalone-update-" + stamp
	updateChannel, err := dir.Users.Watch(&directory.Channel{Id: updateChannelID, Address: address, Type: "web_hook"}).Event("update").Do()
	if err != nil {
		return fmt.Errorf("user update watch: %w", err)
	}
	defer dir.Channels.Stop(updateChannel).Do()
	if err := waitNotice(notices, updateChannelID, "sync"); err != nil {
		return err
	}
	if _, err := dir.Users.Patch(source.Id, &directory.User{Archived: true}).Do(); err != nil {
		return fmt.Errorf("archive user: %w", err)
	}
	if err := waitNotice(notices, updateChannelID, "update"); err != nil {
		return err
	}
	if _, err := dir.Users.Patch(source.Id, &directory.User{Suspended: true}).Do(); err != nil {
		return fmt.Errorf("suspend user: %w", err)
	}
	if err := waitNotice(notices, updateChannelID, "update"); err != nil {
		return err
	}
	if err := dir.Users.Delete(source.Id).Do(); err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	for _, item := range []struct {
		base string
		data map[string]any
	}{{driveURL, file}, {calendarURL, event}} {
		got, err := fixture(http.MethodGet, item.base+"/"+item.data["id"].(string), nil)
		if err != nil || got["ownerUserId"] != destination.Id {
			return fmt.Errorf("ownership after source deletion: %v, %v", got, err)
		}
	}
	if err := dir.Users.Undelete(source.Id, &directory.UserUndelete{OrgUnitPath: "/"}).Do(); err != nil {
		return fmt.Errorf("restore user: %w", err)
	}
	if got, err := dir.Users.Get(source.Id).Do(); err != nil || !got.Archived || !got.Suspended {
		return fmt.Errorf("restored user readback: %v, %v", got, err)
	}
	if err := dir.Groups.Delete(group.Id).Do(); err != nil {
		return fmt.Errorf("delete group: %w", err)
	}
	if _, err := dir.Groups.Get(group.Id).Do(); err == nil {
		return errors.New("deleted group is still readable")
	}
	if groups, err := dir.Groups.List().Customer("my_customer").Do(); err != nil || hasGroup(groups.Groups, group.Id) {
		return fmt.Errorf("deleted group still listed: %v, %v", groups, err)
	}
	if activities, err := rep.Activities.List("all", "admin").EventName("UPDATE_GROUP_MEMBER").Do(); err != nil || len(activities.Items) == 0 {
		return fmt.Errorf("member activity: %v, %v", activities, err)
	}
	fmt.Println("standalone Workspace workflow passed")
	return nil
}

func waitNotice(notices <-chan notice, channel, state string) error {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-notices:
			if got.channel == channel && got.state == state {
				return nil
			}
		case <-timer.C:
			return fmt.Errorf("timed out waiting for %s notice on %s", state, channel)
		}
	}
}

func fixture(method, url string, payload map[string]any) (map[string]any, error) {
	var body []byte
	var err error
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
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
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fixture %s %s returned %s", method, url, resp.Status)
	}
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

func hasGroup(groups []*directory.Group, id string) bool {
	for _, group := range groups {
		if group.Id == id {
			return true
		}
	}
	return false
}

func hasUser(users []*directory.User, id string) bool {
	for _, user := range users {
		if user.Id == id {
			return true
		}
	}
	return false
}
