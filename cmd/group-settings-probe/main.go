// group-settings-probe records the same disposable-group cases against a live
// Workspace tenant or a local emulator. It never writes to an existing group.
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
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/misfitdev/floci-gws/internal/probegroup"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
)

type caseResult struct {
	Case     string          `json:"case"`
	Request  map[string]any  `json:"request,omitempty"`
	Status   int             `json:"status"`
	Reason   string          `json:"reason,omitempty"`
	Message  string          `json:"message,omitempty"`
	Readback map[string]any  `json:"readback,omitempty"`
	Response map[string]any  `json:"response,omitempty"`
	Checks   map[string]bool `json:"checks,omitempty"`
}

func main() {
	mode := flag.String("mode", "local", "local or live")
	endpoint := flag.String("endpoint", "http://127.0.0.1:4590", "local emulator origin")
	domain := flag.String("domain", "", "test group domain; defaults to delegated admin domain")
	output := flag.String("output", "", "JSONL output path; stdout if empty")
	suite := flag.String("suite", "core", "core, legacy, methods, interactions, mail, archive, archive_transition, reply_validation, identity, invalid_enums, invalid_booleans, raw, or alias")
	flag.Parse()
	if err := run(*mode, *endpoint, *domain, *output, *suite); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(mode, endpoint, domain, output, suite string) (runErr error) {
	switch suite {
	case "core", "legacy", "methods", "interactions", "mail", "archive", "archive_transition", "reply_validation",
		"identity", "invalid_enums", "invalid_booleans", "raw", "alias":
	default:
		return fmt.Errorf("invalid suite %q", suite)
	}
	rawClient := &http.Client{Timeout: 15 * time.Second}
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, 12*time.Minute)
	defer cancel()
	rawBase := "https://groupssettings.googleapis.com/groups/v1/groups/"
	wait := time.Duration(0)
	if mode == "live" {
		admin := os.Getenv("FLOCI_GWS_LIVE_ADMIN_EMAIL")
		if admin == "" {
			return errors.New("FLOCI_GWS_LIVE_ADMIN_EMAIL is required")
		}
		if domain == "" {
			_, domain, _ = strings.Cut(admin, "@")
		}
		key, err := os.ReadFile(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"))
		if err != nil {
			return err
		}
		cfg, err := google.JWTConfigFromJSON(key, directory.AdminDirectoryGroupScope, groupssettings.AppsGroupsSettingsScope)
		if err != nil {
			return err
		}
		cfg.Subject = admin
		// Token refreshes also serve cleanup after the main probe is canceled.
		tokenCtx := context.WithValue(context.Background(), oauth2.HTTPClient, rawClient)
		rawClient = oauth2.NewClient(tokenCtx, cfg.TokenSource(tokenCtx))
		rawClient.Timeout = 15 * time.Second
		wait = 8 * time.Second
	} else if mode == "local" {
		if domain == "" {
			domain = "example.test"
		}
	} else {
		return fmt.Errorf("invalid mode %q", mode)
	}
	if domain == "" || strings.ContainsAny(domain, "/@ ") {
		return errors.New("invalid test domain")
	}
	var dirEndpoint, settingsEndpoint string
	if mode == "local" {
		origin := strings.TrimRight(endpoint, "/")
		dirEndpoint = origin + "/"
		settingsEndpoint = origin + "/groups/v1/groups/"
		rawBase = settingsEndpoint
	}
	dirOptions := []option.ClientOption{option.WithHTTPClient(rawClient)}
	settingsOptions := []option.ClientOption{option.WithHTTPClient(rawClient)}
	if mode == "local" {
		dirOptions = append(dirOptions, option.WithEndpoint(dirEndpoint))
		settingsOptions = append(settingsOptions, option.WithEndpoint(settingsEndpoint))
	}
	dir, err := directory.NewService(ctx, dirOptions...)
	if err != nil {
		return err
	}
	settings, err := groupssettings.NewService(ctx, settingsOptions...)
	if err != nil {
		return err
	}
	var writer io.Writer = os.Stdout
	if output != "" {
		file, err := os.Create(output)
		if err != nil {
			return err
		}
		defer func() { runErr = errors.Join(runErr, file.Close()) }()
		writer = file
	}
	encode := json.NewEncoder(writer)
	name := fmt.Sprintf("floci-gcp-settings-probe-%d", time.Now().UnixNano())
	address := name + "@" + domain
	group, err := dir.Groups.Insert(&directory.Group{Email: address, Name: name}).Context(ctx).Do()
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return probegroup.CreateFailed(cleanupCtx, dir, address, name, wait, err)
	}
	removed := false
	addresses := []string{address}
	if suite == "identity" {
		addresses = append(addresses, name+"-new@"+domain)
	}
	defer func() {
		if removed {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := probegroup.Delete(cleanupCtx, dir, group.Id, addresses, wait); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("clean up disposable group %q: %w", group.Id, err))
		}
	}()
	initial, err := waitForSettings(ctx, settings, address, wait, false)
	if err != nil {
		return fmt.Errorf("settings not readable after creation: %w", err)
	}
	if err := encode.Encode(caseResult{Case: "default", Status: initial.HTTPStatusCode, Readback: snapshot(initial)}); err != nil {
		return err
	}
	type probeCase struct {
		name   string
		body   *groupssettings.Groups
		method string
	}
	cases := []probeCase{
		{name: "mixed_visibility", body: &groupssettings.Groups{WhoCanDiscoverGroup: "ANYONE_CAN_DISCOVER", WhoCanViewGroup: "ALL_MANAGERS_CAN_VIEW", WhoCanViewMembership: "ALL_MANAGERS_CAN_VIEW", IncludeInGlobalAddressList: "false"}},
		{name: "join_rejected", body: &groupssettings.Groups{WhoCanJoin: "ANYONE_CAN_JOIN"}},
		{name: "join_with_external", body: &groupssettings.Groups{AllowExternalMembers: "true", WhoCanJoin: "ANYONE_CAN_JOIN"}},
		{name: "posting_rejected", body: &groupssettings.Groups{WhoCanPostMessage: "NONE_CAN_POST"}},
		{name: "archive_only", body: &groupssettings.Groups{ArchiveOnly: "true"}},
		{name: "collaborative_inbox", body: &groupssettings.Groups{EnableCollaborativeInbox: "true", WhoCanAssistContent: "ALL_MEMBERS"}},
		{name: "moderate_members", body: &groupssettings.Groups{WhoCanModerateMembers: "ALL_MEMBERS"}},
		{name: "legacy_modify_members", body: &groupssettings.Groups{WhoCanModifyMembers: "OWNERS_ONLY"}},
		{name: "invalid_discovery", body: &groupssettings.Groups{WhoCanDiscoverGroup: "INVALID_VISIBILITY"}},
	}
	if suite == "legacy" {
		cases = nil
		for _, field := range []string{
			"whoCanDeleteTopics", "whoCanEnterFreeFormTags", "whoCanHideAbuse",
			"whoCanLockTopics", "whoCanMakeTopicsSticky", "whoCanMarkFavoriteReplyOnAnyTopic",
			"whoCanMarkFavoriteReplyOnOwnTopic", "whoCanMarkNoResponseNeeded",
			"whoCanMoveTopicsOut", "whoCanPostAnnouncements", "whoCanUnassignTopic",
			"whoCanUnmarkFavoriteReplyOnAnyTopic",
		} {
			body, err := settingBody(field, "ALL_MEMBERS")
			if err != nil {
				return err
			}
			cases = append(cases, probeCase{name: "direct_" + field, body: body})
		}
		cases = append(cases,
			probeCase{name: "custom_reply_to", body: &groupssettings.Groups{ReplyTo: "REPLY_TO_CUSTOM", CustomReplyTo: "reply@example.test"}},
			probeCase{name: "default_sender_group", body: &groupssettings.Groups{MembersCanPostAsTheGroup: "true", DefaultSender: "GROUP"}},
			probeCase{name: "font_default", body: &groupssettings.Groups{MessageDisplayFont: "DEFAULT_FONT"}},
		)
	} else if suite == "methods" {
		cases = []probeCase{
			{name: "patch_language", body: &groupssettings.Groups{PrimaryLanguage: "fr"}},
			{name: "sparse_update", body: &groupssettings.Groups{AllowWebPosting: "false"}, method: "update"},
			{name: "invalid_bool", body: &groupssettings.Groups{AllowWebPosting: "yes"}},
			{name: "full_update", method: "full_update"},
		}
	} else if suite == "interactions" {
		cases = []probeCase{
			{name: "membership_beyond_discovery", body: &groupssettings.Groups{WhoCanDiscoverGroup: "ALL_MEMBERS_CAN_DISCOVER", WhoCanViewMembership: "ALL_IN_DOMAIN_CAN_VIEW"}},
			{name: "public_discovery_and_domain_membership", body: &groupssettings.Groups{WhoCanDiscoverGroup: "ANYONE_CAN_DISCOVER", WhoCanViewMembership: "ALL_IN_DOMAIN_CAN_VIEW"}},
			{name: "manager_message_view", body: &groupssettings.Groups{WhoCanViewGroup: "ALL_MANAGERS_CAN_VIEW"}},
			{name: "member_manage_with_domain_view", body: &groupssettings.Groups{WhoCanModerateMembers: "ALL_MEMBERS"}},
			{name: "narrow_membership_rejected", body: &groupssettings.Groups{WhoCanViewMembership: "ALL_MANAGERS_CAN_VIEW"}},
			{name: "narrow_membership_and_management", body: &groupssettings.Groups{WhoCanViewMembership: "ALL_MANAGERS_CAN_VIEW", WhoCanModerateMembers: "OWNERS_ONLY"}},
			{name: "external_join_rejected", body: &groupssettings.Groups{WhoCanJoin: "ANYONE_CAN_JOIN"}},
			{name: "external_join_allowed", body: &groupssettings.Groups{AllowExternalMembers: "true", WhoCanJoin: "ANYONE_CAN_JOIN"}},
			{name: "archive_posting_rejected", body: &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "NONE_CAN_POST"}},
			{name: "collaborative_permissions", body: &groupssettings.Groups{EnableCollaborativeInbox: "true", WhoCanAssistContent: "ALL_MEMBERS"}},
			{name: "legacy_assignment_ignored", body: &groupssettings.Groups{WhoCanAssignTopics: "OWNERS_ONLY"}},
		}
	} else if suite == "mail" {
		cases = []probeCase{
			{name: "custom_reply_external", body: &groupssettings.Groups{CustomReplyTo: "reply@example.test"}},
			{name: "custom_reply_group", body: &groupssettings.Groups{CustomReplyTo: address}},
			{name: "reply_to_custom", body: &groupssettings.Groups{ReplyTo: "REPLY_TO_CUSTOM"}},
			{name: "custom_reply_combined", body: &groupssettings.Groups{ReplyTo: "REPLY_TO_CUSTOM", CustomReplyTo: address}},
			{name: "default_sender_group", body: &groupssettings.Groups{MembersCanPostAsTheGroup: "true", DefaultSender: "GROUP"}},
		}
	} else if suite == "archive" {
		cases = []probeCase{
			{name: "archive_only_true", body: &groupssettings.Groups{ArchiveOnly: "true"}},
			{name: "posting_none", body: &groupssettings.Groups{WhoCanPostMessage: "NONE_CAN_POST"}},
			{name: "archive_and_posting_none", body: &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "NONE_CAN_POST"}},
			{name: "archive_only_false", body: &groupssettings.Groups{ArchiveOnly: "false"}},
			{name: "posting_all", body: &groupssettings.Groups{WhoCanPostMessage: "ALL_MEMBERS_CAN_POST"}},
			{name: "archive_false_and_posting_all", body: &groupssettings.Groups{ArchiveOnly: "false", WhoCanPostMessage: "ALL_MEMBERS_CAN_POST"}},
			{name: "archive_true_and_posting_all", body: &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "ALL_MEMBERS_CAN_POST"}},
		}
	} else if suite == "archive_transition" {
		cases = []probeCase{
			{name: "enter_archive", body: &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "NONE_CAN_POST"}},
			{name: "enable_posting_on_archived_group", body: &groupssettings.Groups{WhoCanPostMessage: "ALL_MEMBERS_CAN_POST"}},
			{name: "restore_archive", body: &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "NONE_CAN_POST"}},
			{name: "keep_archive_and_enable_posting", body: &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "ALL_MEMBERS_CAN_POST"}},
		}
	} else if suite == "reply_validation" {
		cases = []probeCase{
			{name: "reply_same_domain_unknown", body: &groupssettings.Groups{CustomReplyTo: "floci-gcp-reply-unknown@" + domain}},
			{name: "reply_group_address", body: &groupssettings.Groups{CustomReplyTo: address}},
			{name: "reply_gmail", body: &groupssettings.Groups{CustomReplyTo: "reply@gmail.com"}},
			{name: "reply_invalid_syntax", body: &groupssettings.Groups{CustomReplyTo: "invalid"}},
		}
	} else if suite == "identity" {
		cases = nil
	} else if suite == "raw" {
		cases = nil
	} else if suite == "alias" {
		cases = nil
	} else if suite == "invalid_enums" {
		cases = nil
		for _, field := range []string{
			"default_sender", "messageDisplayFont", "messageModerationLevel", "replyTo", "spamModerationLevel",
			"whoCanAdd", "whoCanApproveMembers", "whoCanApproveMessages", "whoCanAssignTopics",
			"whoCanAssistContent", "whoCanBanUsers", "whoCanContactOwner", "whoCanDeleteAnyPost",
			"whoCanDeleteTopics", "whoCanDiscoverGroup", "whoCanEnterFreeFormTags", "whoCanHideAbuse",
			"whoCanInvite", "whoCanJoin", "whoCanLeaveGroup", "whoCanLockTopics",
			"whoCanMakeTopicsSticky", "whoCanMarkDuplicate", "whoCanMarkFavoriteReplyOnAnyTopic",
			"whoCanMarkFavoriteReplyOnOwnTopic", "whoCanMarkNoResponseNeeded", "whoCanModerateContent",
			"whoCanModerateMembers", "whoCanModifyMembers", "whoCanModifyTagsAndCategories",
			"whoCanMoveTopicsIn", "whoCanMoveTopicsOut", "whoCanPostAnnouncements", "whoCanPostMessage",
			"whoCanTakeTopics", "whoCanUnassignTopic", "whoCanUnmarkFavoriteReplyOnAnyTopic",
			"whoCanViewGroup", "whoCanViewMembership",
		} {
			body, err := settingBody(field, "INVALID_ENUM")
			if err != nil {
				return err
			}
			cases = append(cases, probeCase{name: "invalid_" + field, body: body})
		}
	} else if suite == "invalid_booleans" {
		cases = nil
		for _, field := range []string{
			"allowExternalMembers", "allowGoogleCommunication", "allowWebPosting", "archiveOnly",
			"customRolesEnabledForSettingsToBeMerged", "enableCollaborativeInbox", "favoriteRepliesOnTop",
			"includeCustomFooter", "includeInGlobalAddressList", "isArchived",
			"membersCanPostAsTheGroup", "sendMessageDenyNotification", "showInGroupDirectory",
		} {
			body, err := settingBody(field, "yes")
			if err != nil {
				return err
			}
			cases = append(cases, probeCase{name: "invalid_" + field, body: body})
		}
	}
	for _, test := range cases {
		if test.method == "full_update" {
			test.body, err = settings.Groups.Get(address).Context(ctx).Do()
			if err != nil {
				return fmt.Errorf("full update input: %w", err)
			}
		}
		request := snapshot(test.body)
		var response *groupssettings.Groups
		var callErr error
		if test.method == "update" || test.method == "full_update" {
			response, callErr = settings.Groups.Update(address, test.body).Context(ctx).Do()
		} else {
			response, callErr = settings.Groups.Patch(address, test.body).Context(ctx).Do()
		}
		result := caseResult{Case: test.name, Request: request}
		if response != nil {
			result.Status = response.HTTPStatusCode
		}
		if callErr != nil {
			var apiErr *googleapi.Error
			if !errors.As(callErr, &apiErr) {
				return fmt.Errorf("%s: %w", test.name, callErr)
			}
			result.Status, result.Message = apiErr.Code, apiErr.Message
			if len(apiErr.Errors) > 0 {
				result.Reason = apiErr.Errors[0].Reason
			}
		}
		readbackWait := wait
		if callErr != nil && wait > 0 {
			readbackWait = 2 * time.Second
		}
		if err := probegroup.Wait(ctx, readbackWait); err != nil {
			// The mutation already ran; keep its observed result.
			return errors.Join(err, encode.Encode(result))
		}
		got, err := settings.Groups.Get(address).Context(ctx).Do()
		if err != nil {
			return errors.Join(fmt.Errorf("%s readback: %w", test.name, err), encode.Encode(result))
		}
		result.Readback = snapshot(got)
		if err := encode.Encode(result); err != nil {
			return err
		}
		if suite == "archive_transition" && (test.name == "enter_archive" || test.name == "restore_archive") &&
			(callErr != nil || got.ArchiveOnly != "true" || got.WhoCanPostMessage != "NONE_CAN_POST") {
			return fmt.Errorf("%s: could not establish archive mode before testing the transition", test.name)
		}
	}
	if suite == "identity" {
		return probeIdentity(ctx, dir, settings, encode, group.Id, address, name, domain, wait, &removed)
	}
	if suite == "raw" {
		return probeRaw(ctx, rawClient, rawBase, settings, encode, address, wait)
	}
	if suite == "alias" {
		return probeAlias(ctx, dir, settings, encode, group.Id, address, name+"-alias@"+domain, wait)
	}
	return nil
}

func probeAlias(ctx context.Context, dir *directory.Service, settings *groupssettings.Service, encode *json.Encoder, groupID, address, alias string, wait time.Duration) error {
	if err := probegroup.Wait(ctx, wait); err != nil {
		return err
	}
	for _, test := range []struct{ name, key, alias string }{
		{"manual_alias_create_by_id", groupID, alias},
		{"manual_alias_create_by_email", address, strings.Replace(alias, "-alias@", "-alias2@", 1)},
	} {
		created, callErr := dir.Groups.Aliases.Insert(test.key, &directory.Alias{Alias: test.alias}).Context(ctx).Do()
		result := caseResult{Case: test.name}
		if created != nil {
			result.Status = created.HTTPStatusCode
		}
		if callErr != nil {
			var apiErr *googleapi.Error
			if !errors.As(callErr, &apiErr) {
				return callErr
			}
			result.Status, result.Message = apiErr.Code, apiErr.Message
			if len(apiErr.Errors) > 0 {
				result.Reason = apiErr.Errors[0].Reason
			}
		} else {
			if err := probegroup.Wait(ctx, wait); err != nil {
				return err
			}
			got, err := settings.Groups.Get(test.alias).Context(ctx).Do()
			if err != nil && !isHTTPStatus(err, http.StatusNotFound) {
				return fmt.Errorf("%s Settings alias readback: %w", test.name, err)
			}
			result.Checks = map[string]bool{"settings_alias_resolves": err == nil && got.Email == address}
		}
		if err := encode.Encode(result); err != nil {
			return err
		}
	}
	return nil
}

func probeRaw(ctx context.Context, client *http.Client, base string, settings *groupssettings.Service, encode *json.Encoder, address string, wait time.Duration) error {
	cases := []struct {
		name string
		body map[string]any
	}{
		{"boolean_type", map[string]any{"allowWebPosting": true}},
		{"enum_type", map[string]any{"whoCanJoin": 7}},
		{"integer_type", map[string]any{"maxMessageBytes": "bad"}},
		{"string_type", map[string]any{"description": 12}},
		{"null_value", map[string]any{"includeInGlobalAddressList": nil}},
		{"unknown_field", map[string]any{"notAGroupSetting": "value"}},
		{"discovery_only", map[string]any{"allowExternalMembers": "true", "whoCanAddExternalMembers": "END_USERS_CAN_ADD_EXTERNAL_MEMBERS"}},
		{"discovery_only_other", map[string]any{"whoCanAddExternalMembers": "ONLY_ADMINS_CAN_ADD_EXTERNAL_MEMBERS"}},
		{"discovery_only_invalid", map[string]any{"whoCanAddExternalMembers": "INVALID_ENUM"}},
	}
	for _, test := range cases {
		body, err := json.Marshal(test.body)
		if err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPatch, base+url.PathEscape(address), bytes.NewReader(body))
		if err != nil {
			return err
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return fmt.Errorf("raw %s: %w", test.name, err)
		}
		var payload map[string]any
		decodeErr := json.NewDecoder(response.Body).Decode(&payload)
		response.Body.Close()
		result := caseResult{Case: test.name, Request: test.body, Status: response.StatusCode}
		if decodeErr != nil {
			return errors.Join(fmt.Errorf("raw %s response HTTP %d: %w", test.name, response.StatusCode, decodeErr), encode.Encode(result))
		}
		if response.StatusCode >= 400 {
			if problem, ok := payload["error"].(map[string]any); ok {
				result.Message, _ = problem["message"].(string)
				if details, ok := problem["errors"].([]any); ok && len(details) > 0 {
					if detail, ok := details[0].(map[string]any); ok {
						result.Reason, _ = detail["reason"].(string)
					}
				}
			}
		} else {
			delete(payload, "email")
			delete(payload, "name")
			result.Response = payload
		}
		readbackWait := wait
		if response.StatusCode >= 400 && wait > 0 {
			readbackWait = 2 * time.Second
		}
		if err := probegroup.Wait(ctx, readbackWait); err != nil {
			// The mutation already ran; keep its observed result.
			return errors.Join(err, encode.Encode(result))
		}
		got, err := settings.Groups.Get(address).Context(ctx).Do()
		if err != nil {
			return errors.Join(fmt.Errorf("raw %s readback: %w", test.name, err), encode.Encode(result))
		}
		result.Readback = snapshot(got)
		if err := encode.Encode(result); err != nil {
			return err
		}
	}
	return nil
}

func probeIdentity(ctx context.Context, dir *directory.Service, settings *groupssettings.Service, encode *json.Encoder, id, address, name, domain string, wait time.Duration, removed *bool) error {
	renamed := name + "-renamed"
	renamedSettings, err := settings.Groups.Patch(address, &groupssettings.Groups{Name: renamed}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("settings name rename: %w", err)
	}
	if err := probegroup.Wait(ctx, wait); err != nil {
		return err
	}
	identity, err := dir.Groups.Get(id).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("Directory readback after name rename: %w", err)
	}
	got, err := settings.Groups.Get(address).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("Settings readback after name rename: %w", err)
	}
	if err := encode.Encode(caseResult{Case: "settings_name_rename", Status: renamedSettings.HTTPStatusCode, Readback: snapshot(got), Checks: map[string]bool{"directory_name_matches": identity.Name == renamed, "settings_name_matches": got.Name == renamed}}); err != nil {
		return err
	}
	newAddress := name + "-new@" + domain
	renamedGroup, err := dir.Groups.Patch(id, &directory.Group{Email: newAddress}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("Directory email rename: %w", err)
	}
	got, err = waitForSettings(ctx, settings, newAddress, wait, false)
	if err != nil {
		return fmt.Errorf("Settings readback after email rename: %w", err)
	}
	identity, err = dir.Groups.Get(id).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("Directory readback after email rename: %w", err)
	}
	oldSettings, oldErr := settings.Groups.Get(address).Context(ctx).Do()
	if oldErr != nil && !isHTTPStatus(oldErr, http.StatusNotFound) {
		return fmt.Errorf("Settings readback by old email: %w", oldErr)
	}
	oldDirectory, oldDirectoryErr := dir.Groups.Get(address).Context(ctx).Do()
	if oldDirectoryErr != nil && !isHTTPStatus(oldDirectoryErr, http.StatusNotFound) {
		return fmt.Errorf("Directory readback by old email: %w", oldDirectoryErr)
	}
	if err := encode.Encode(caseResult{Case: "directory_email_rename", Status: renamedGroup.HTTPStatusCode, Readback: snapshot(got), Checks: map[string]bool{
		"directory_email_matches":    identity.Email == newAddress,
		"settings_email_matches":     got.Email == newAddress,
		"old_settings_resolves":      oldErr == nil,
		"old_settings_points_to_new": oldErr == nil && oldSettings.Email == newAddress,
		"old_directory_resolves":     oldDirectoryErr == nil && oldDirectory.Email == newAddress,
		"old_email_listed_alias":     slices.Contains(identity.Aliases, address),
	}}); err != nil {
		return err
	}
	if !strings.HasPrefix(identity.Name, "floci-gcp-") || identity.Email != newAddress || identity.Id != id {
		return errors.New("refusing to delete group with unexpected identity")
	}
	if err := dir.Groups.Delete(id).Context(ctx).Do(); err != nil {
		return fmt.Errorf("delete disposable group: %w", err)
	}
	*removed = true
	_, err = waitForSettings(ctx, settings, newAddress, wait, true)
	if err != nil && !isHTTPStatus(err, http.StatusNotFound) {
		return fmt.Errorf("Settings readback after deletion: %w", err)
	}
	result := caseResult{Case: "settings_after_delete", Checks: map[string]bool{"group_deleted": isHTTPStatus(err, 404)}}
	if apiErr := (*googleapi.Error)(nil); errors.As(err, &apiErr) {
		result.Status, result.Message = apiErr.Code, apiErr.Message
		if len(apiErr.Errors) > 0 {
			result.Reason = apiErr.Errors[0].Reason
		}
	}
	return encode.Encode(result)
}

// Poll propagation only for disappearance or recognized transient responses.
func waitForSettings(ctx context.Context, settings *groupssettings.Service, address string, wait time.Duration, deleted bool) (*groupssettings.Groups, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		value, err := settings.Groups.Get(address).Context(ctx).Do()
		missing := isHTTPStatus(err, http.StatusNotFound)
		if deleted && missing || !deleted && err == nil {
			return value, err
		}
		var status *googleapi.Error
		transient := errors.As(err, &status) && (status.Code == http.StatusTooManyRequests || status.Code >= 500)
		if err != nil && !missing && !transient {
			return nil, err
		}
		if wait == 0 {
			return nil, fmt.Errorf("Settings readback did not converge for %s (last result: %v)", address, err)
		}
		if err := probegroup.Wait(ctx, 2*time.Second); err != nil {
			return nil, fmt.Errorf("Settings readback did not converge for %s: %w", address, err)
		}
	}
}

func isHTTPStatus(err error, status int) bool {
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == status
}

func settingBody(field, value string) (*groupssettings.Groups, error) {
	raw, err := json.Marshal(map[string]string{field: value})
	if err != nil {
		return nil, err
	}
	var body groupssettings.Groups
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	return &body, nil
}

func snapshot(value *groupssettings.Groups) map[string]any {
	raw, _ := json.Marshal(value)
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	delete(fields, "email")
	delete(fields, "name")
	if replyTo, ok := fields["customReplyTo"].(string); ok && strings.HasPrefix(replyTo, "floci-gcp-settings-probe-") {
		fields["customReplyTo"] = "<group-email>"
	} else if ok && strings.HasPrefix(replyTo, "floci-gcp-reply-unknown@") {
		fields["customReplyTo"] = "<unknown-in-domain>"
	}
	return fields
}
