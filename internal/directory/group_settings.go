package directory

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

//go:embed group_settings_defaults.json
var groupSettingsDefaultsJSON []byte

func newGroupSettings() object {
	var settings object
	if err := json.Unmarshal(groupSettingsDefaultsJSON, &settings); err != nil {
		panic("invalid embedded Groups Settings defaults: " + err.Error())
	}
	return settings
}

func groupSettingsView(group *record) object {
	settings := clone(group.settings)
	settings["kind"] = "groupsSettings#groups"
	settings["email"] = str(group.data, "email")
	settings["name"] = str(group.data, "name")
	for _, field := range []string{"customFooterText", "defaultMessageDenyNotificationText"} {
		if _, present := settings[field]; !present {
			settings[field] = ""
		}
	}
	settings["defaultSender"] = "DEFAULT_SELF"
	if description, ok := group.data["description"]; ok {
		settings["description"] = description
	} else {
		settings["description"] = ""
	}
	return settings
}

// ServeSettingsHTTP serves the published Groups Settings v1 group path on the
// same state store as Directory. Google identifies these resources by email.
func (d *Directory) ServeSettingsHTTP(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveSettingsLocked)
}

func (d *Directory) serveSettingsLocked(w http.ResponseWriter, r *http.Request) {
	const prefix = "/groups/v1/groups/"
	key := strings.TrimPrefix(r.URL.Path, prefix)
	if !strings.HasPrefix(r.URL.Path, prefix) || key == "" || strings.Contains(key, "/") {
		writeError(w, missing("route not found"))
		return
	}
	if !strings.Contains(key, "@") {
		writeError(w, bad("Missing/Invalid attribute value: id"))
		return
	}
	group, err := d.lookup("group", key)
	if err != nil {
		writeError(w, missing("A system error has occurred"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, groupSettingsView(group))
	case http.MethodPatch, http.MethodPut:
		result, err := d.changeGroupSettings(r, group)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	default:
		writeError(w, missing("route not found"))
	}
}

var groupSettingBooleans = map[string]bool{
	"allowExternalMembers": true, "allowGoogleCommunication": true,
	"allowWebPosting": true, "archiveOnly": true,
	"customRolesEnabledForSettingsToBeMerged": true,
	"enableCollaborativeInbox":                true, "favoriteRepliesOnTop": true,
	"includeCustomFooter": true, "includeInGlobalAddressList": true,
	"isArchived": true, "membersCanPostAsTheGroup": true,
	"sendMessageDenyNotification": true, "showInGroupDirectory": true,
}

// These published legacy or constant fields are treated as ignored. Live
// probes confirmed this for representative fields; the remaining entries
// still need direct parity checks. Current permission fields drive mirrors.
var groupSettingIgnored = map[string]bool{
	"maxMessageBytes": true, "messageDisplayFont": true,
	"default_sender": true, "favoriteRepliesOnTop": true,
	"showInGroupDirectory": true, "whoCanAdd": true, "whoCanAddReferences": true,
	"whoCanApproveMessages": true, "whoCanAssignTopics": true, "whoCanBanUsers": true,
	"whoCanDeleteAnyPost": true, "whoCanDeleteTopics": true,
	"whoCanEnterFreeFormTags": true, "whoCanHideAbuse": true,
	"whoCanInvite": true, "whoCanLockTopics": true, "whoCanMakeTopicsSticky": true,
	"whoCanMarkDuplicate": true, "whoCanMarkFavoriteReplyOnAnyTopic": true,
	"whoCanMarkFavoriteReplyOnOwnTopic": true, "whoCanMarkNoResponseNeeded": true,
	"whoCanModifyTagsAndCategories": true, "whoCanMoveTopicsIn": true,
	"whoCanMoveTopicsOut": true, "whoCanPostAnnouncements": true,
	"whoCanTakeTopics": true, "whoCanUnassignTopic": true,
	"whoCanUnmarkFavoriteReplyOnAnyTopic": true,
}

func settingBadRequest(message string) error {
	return &apiError{status: 400, reason: "badRequest", text: message, googleStatus: "INVALID_ARGUMENT"}
}

func settingInvalid(value string) error {
	return bad("Invalid value for: " + value + " is not a valid value")
}

func (d *Directory) changeGroupSettings(r *http.Request, group *record) (object, error) {
	body, err := decode(r)
	if err != nil {
		return nil, err
	}
	candidate := clone(group.settings)
	responseOnly := object{}
	name, description := str(group.data, "name"), str(group.data, "description")
	keys := make([]string, 0, len(body))
	for key := range body {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		value := body[key]
		kind, known := groupSettingFields[key]
		if !known {
			// Google's Settings endpoint accepts and ignores unknown JSON keys.
			continue
		}
		if value == nil {
			delete(body, key)
			continue
		}
		if kind == "integer" {
			if _, ok := integer(value); !ok {
				return nil, bad(fmt.Sprintf("Invalid value at 'group_settings.max_message_bytes' (TYPE_INT32), %q", fmt.Sprint(value)))
			}
		} else {
			text, ok := value.(string)
			if !ok {
				switch value.(type) {
				case bool, float64:
					text = fmt.Sprint(value)
					value = text
					body[key] = text
				default:
					return nil, bad("invalid " + key)
				}
			}
			if groupSettingBooleans[key] && text != "true" && text != "false" {
				return nil, settingInvalid(text)
			}
			if choices := groupSettingEnums[key]; key != "default_sender" && len(choices) > 0 && !slices.Contains(choices, text) {
				return nil, settingInvalid(text)
			}
		}
		text, _ := value.(string)
		if groupSettingIgnored[key] {
			continue
		}
		switch key {
		case "email", "kind", "customRolesEnabledForSettingsToBeMerged":
			// Identity and output fields are managed elsewhere.
			continue
		case "archiveOnly":
			// Resolve this after posting is parsed: live Google ties archive-only
			// mode to NONE_CAN_POST and may restore posting when disabling it.
			continue
		case "customReplyTo":
			// Google accepts a reply address in the group domain and ordinary
			// external domains, but rejects malformed or external reserved-TLD
			// addresses. The accepted value was omitted from later GETs.
			parsed, parseErr := mail.ParseAddress(text)
			_, replyDomain, hasDomain := strings.Cut(text, "@")
			_, groupDomain, _ := strings.Cut(str(group.data, "email"), "@")
			if parseErr != nil || parsed.Address != text || !hasDomain || (replyDomain != groupDomain && reservedReplyDomain(replyDomain)) {
				return nil, bad("Invalid attribute value: customReplyTo ")
			}
			continue
		case "name":
			if text == "" {
				return nil, bad("invalid name")
			}
			name = text
		case "description":
			description = text
		case "customFooterText":
			length := utf8.RuneCountInString(text)
			if length > 1000 {
				return nil, bad(fmt.Sprintf("Invalid attribute value: customFooterText. Current customfooter text length is %d. Max length is 1000", length))
			}
			candidate[key] = value
		case "whoCanAddExternalMembers":
			if str(candidate, "allowExternalMembers") == "true" {
				// Live PATCH echoes this discovery field, but GET omits it even
				// after convergence. The generated Go client omits it entirely.
				responseOnly[key] = value
			}
		default:
			candidate[key] = value
		}
	}
	if archive, present := body["archiveOnly"]; present {
		_, postingPresent := body["whoCanPostMessage"]
		if archive == "true" {
			if str(candidate, "whoCanPostMessage") == "NONE_CAN_POST" {
				candidate["archiveOnly"] = "true"
			}
		} else {
			candidate["archiveOnly"] = "false"
			if str(group.settings, "archiveOnly") == "true" && !postingPresent && str(candidate, "whoCanPostMessage") == "NONE_CAN_POST" {
				candidate["whoCanPostMessage"] = "ALL_MANAGERS_CAN_POST"
			}
		}
	}
	if str(candidate, "whoCanJoin") == "ANYONE_CAN_JOIN" && str(candidate, "allowExternalMembers") != "true" {
		return nil, settingBadRequest("Failed request validation in update settings: GROUP_SETTINGS_WHO_CAN_JOIN_ALL_USERS_NOT_ALLOWED_IN_DOMAIN,GROUP_SETTINGS_WHO_CAN_JOIN_MODERATED_ALL_USERS_NOT_ALLOWED_IN_DOMAIN")
	}
	if str(candidate, "whoCanPostMessage") == "NONE_CAN_POST" && str(candidate, "archiveOnly") != "true" {
		return nil, bad("Invalid attribute value: whoCanPostMessages=NONE_CAN_POST. To set PostPermissions to NONE_CAN_POST, please use enable ArchiveOnly mode.")
	}
	if membershipVisibility(str(candidate, "whoCanViewMembership")) > discoveryVisibility(str(candidate, "whoCanDiscoverGroup")) {
		return nil, settingBadRequest("Failed request validation in update settings: WHO_CAN_VIEW_MEMBERSHIP_CANNOT_BE_BROADER_THAN_WHO_CAN_SEE_GROUP")
	}
	applyGroupPermissionMirrors(candidate, body)
	if memberManagementVisibility(str(candidate, "whoCanModerateMembers")) > memberViewingAccess(str(candidate, "whoCanViewMembership")) {
		return nil, settingBadRequest("Failed request validation in update settings: DONT_USE_OR_ELSE_WHO_CAN_MANAGE_MEMBERS_CANNOT_BE_BROADER_THAN_WHO_CAN_VIEW_MEMBERSHIP")
	}
	// A fresh live group exposes NONE here, but the first successful Settings
	// mutation normalizes this legacy value to the current metadata permission.
	firstUpdate := !group.settingsNormalized
	candidate["whoCanMarkFavoriteReplyOnOwnTopic"] = candidate["whoCanAssistContent"]
	changed := !reflect.DeepEqual(candidate, group.settings) || name != str(group.data, "name") || description != str(group.data, "description")
	group.settings = candidate
	group.settingsNormalized = true
	if name != str(group.data, "name") || description != str(group.data, "description") {
		group.data["name"] = name
		group.data["description"] = description
		group.data["etag"] = etag(str(group.data, "id"), d.idRevision())
	}
	result := groupSettingsView(group)
	if firstUpdate {
		// The live PATCH response still carries the pre-normalized legacy
		// field; the subsequent GET exposes the normalized value.
		result["whoCanMarkFavoriteReplyOnOwnTopic"] = "NONE"
	}
	for key, value := range responseOnly {
		result[key] = value
	}
	if changed {
		d.recordActivityLocked("CHANGE_GROUP_SETTING", "GROUP_SETTINGS", group.domain, str(group.data, "id"), "", "", "")
	}
	return result, nil
}

func reservedReplyDomain(domain string) bool {
	for _, suffix := range []string{".test", ".invalid", ".localhost", ".example"} {
		if strings.HasSuffix(strings.ToLower(domain), suffix) {
			return true
		}
	}
	return false
}

func applyGroupPermissionMirrors(settings, body object) {
	_, modernMembers := body["whoCanModerateMembers"]
	_, legacyModify := body["whoCanModifyMembers"]
	_, legacyApprove := body["whoCanApproveMembers"]
	if !modernMembers {
		if legacyModify {
			settings["whoCanModerateMembers"] = body["whoCanModifyMembers"]
		} else if legacyApprove {
			settings["whoCanModerateMembers"] = map[string]string{
				"ALL_MEMBERS_CAN_APPROVE":  "ALL_MEMBERS",
				"ALL_MANAGERS_CAN_APPROVE": "OWNERS_AND_MANAGERS",
				"ALL_OWNERS_CAN_APPROVE":   "OWNERS_ONLY",
				"NONE_CAN_APPROVE":         "NONE",
			}[str(body, "whoCanApproveMembers")]
		}
	}
	if modernMembers || legacyModify || legacyApprove {
		value := str(settings, "whoCanModerateMembers")
		settings["whoCanModifyMembers"] = value
		settings["whoCanBanUsers"] = value
		prefix := map[string]string{
			"ALL_MEMBERS":         "ALL_MEMBERS",
			"OWNERS_AND_MANAGERS": "ALL_MANAGERS",
			"OWNERS_ONLY":         "ALL_OWNERS",
			"NONE":                "NONE",
		}[value]
		settings["whoCanAdd"] = prefix + "_CAN_ADD"
		settings["whoCanInvite"] = prefix + "_CAN_INVITE"
		settings["whoCanApproveMembers"] = prefix + "_CAN_APPROVE"
	}
	if _, changed := body["whoCanModerateContent"]; changed {
		value := settings["whoCanModerateContent"]
		for _, field := range []string{
			"whoCanApproveMessages", "whoCanDeleteAnyPost", "whoCanDeleteTopics",
			"whoCanLockTopics", "whoCanMoveTopicsIn", "whoCanMoveTopicsOut",
			"whoCanPostAnnouncements",
		} {
			settings[field] = value
		}
	}
	if _, changed := body["whoCanAssistContent"]; changed {
		value := settings["whoCanAssistContent"]
		for _, field := range []string{
			"whoCanAssignTopics", "whoCanEnterFreeFormTags", "whoCanHideAbuse",
			"whoCanMakeTopicsSticky", "whoCanMarkDuplicate", "whoCanMarkFavoriteReplyOnAnyTopic",
			"whoCanMarkFavoriteReplyOnOwnTopic", "whoCanMarkNoResponseNeeded",
			"whoCanModifyTagsAndCategories", "whoCanTakeTopics", "whoCanUnassignTopic",
			"whoCanUnmarkFavoriteReplyOnAnyTopic",
		} {
			settings[field] = value
		}
	}
}

func membershipVisibility(value string) int {
	switch value {
	case "ALL_IN_DOMAIN_CAN_VIEW":
		return 3
	case "ALL_MEMBERS_CAN_VIEW":
		return 2
	case "ALL_MANAGERS_CAN_VIEW":
		return 1
	}
	return 0
}

func memberManagementVisibility(value string) int {
	switch value {
	case "ALL_MEMBERS":
		return 2
	case "OWNERS_AND_MANAGERS":
		return 1
	case "OWNERS_ONLY":
		return 1
	}
	return 0
}

func memberViewingAccess(value string) int {
	switch value {
	case "ALL_IN_DOMAIN_CAN_VIEW":
		return 3
	case "ALL_MEMBERS_CAN_VIEW":
		return 2
	case "ALL_MANAGERS_CAN_VIEW":
		return 1
	}
	return 0
}

func discoveryVisibility(value string) int {
	switch value {
	case "ANYONE_CAN_DISCOVER":
		return 4
	case "ALL_IN_DOMAIN_CAN_DISCOVER":
		return 3
	case "ALL_MEMBERS_CAN_DISCOVER":
		return 2
	}
	return 0
}
