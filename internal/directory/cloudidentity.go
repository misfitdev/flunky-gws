package directory

import (
	"net/http"
	"regexp"
	"strings"
)

const discussionLabel = "cloudidentity.googleapis.com/groups.discussion_forum"
const securityLabel = "cloudidentity.googleapis.com/groups.security"

// ServeCloudIdentityHTTP implements Cloud Identity v1 group lookup/get and the
// documented display_name, description, and labels patch masks.
func (d *Directory) ServeCloudIdentityHTTP(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveCloudIdentityLocked)
}

func (d *Directory) serveCloudIdentityLocked(w http.ResponseWriter, r *http.Request) {
	if err := responseFormat(r, "media", "proto"); err != nil {
		writeServiceError(w, err)
		return
	}
	var result any
	status := http.StatusOK
	var err error
	switch {
	case r.URL.Path == "/v1/groups:lookup" && r.Method == http.MethodGet:
		if r.URL.Query().Get("groupKey.namespace") != "" {
			err = unsupported("external identity namespaces are not modeled")
			break
		}
		key := r.URL.Query().Get("groupKey.id")
		if key == "" {
			err = cloudIdentityInvalid("Error(1001): Entity Id must be set.", "group_key.id", true)
			break
		}
		// EntityKey.id is an email address for a Google-managed group. A
		// Directory resource ID is not an interchangeable lookup key.
		address, _, emailErr := email(key)
		if emailErr != nil {
			err = cloudIdentityInvalid("Error(1002): Entity Id must be a valid email address when namespace is not specified.", "group_key.id", true)
			break
		}
		group, lookupErr := d.lookup("group", address)
		err = lookupErr
		if lookupErr != nil {
			err = cloudIdentityDenied(key)
		}
		if err == nil {
			result = object{"name": "groups/" + str(group.data, "id")}
		}
	case strings.HasPrefix(r.URL.Path, "/v1/groups/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/groups/")
		if id == "" || strings.Contains(id, "/") {
			err = bad("name must have the form groups/{group}")
			break
		}
		group := d.groups[id]
		if group == nil {
			if (!cloudIdentityID.MatchString(id) || id == "000000000000000") && !localGroupID.MatchString(id) {
				err = cloudIdentityInvalid("Error(2033): Group resource name has the correct format of `groups/{group_id}`, but it contains an invalid `{group_id}`.", "name", true)
			} else {
				err = cloudIdentityGroupDenied("groups/" + id)
			}
			break
		}
		switch r.Method {
		case http.MethodGet:
			result = cloudIdentityGroup(group)
		case http.MethodPatch:
			result, status, err = d.patchCloudIdentityGroup(r, group)
		default:
			err = unsupported("Cloud Identity group method is not implemented")
		}
	case r.URL.Path == "/v1/groups":
		err = unsupported("Cloud Identity group create/list is not implemented")
	default:
		err = missing("route not found")
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, status, result)
}

func cloudIdentityGroup(group *record) object {
	labels := make(map[string]string, len(group.labels))
	for key, value := range group.labels {
		labels[key] = value
	}
	data := object{"name": "groups/" + str(group.data, "id"), "groupKey": object{"id": str(group.data, "email")}, "displayName": str(group.data, "name"), "labels": labels, "parent": "customers/" + group.customer}
	if description := str(group.data, "description"); description != "" {
		data["description"] = description
	}
	if group.createdAt != "" {
		data["createTime"] = group.createdAt
	}
	if group.updatedAt != "" {
		data["updateTime"] = group.updatedAt
	}
	keys := []object{{"id": str(group.data, "email")}}
	for _, alias := range group.aliases {
		keys = append(keys, object{"id": alias})
	}
	data["additionalGroupKeys"] = keys
	return data
}

func (d *Directory) patchCloudIdentityGroup(r *http.Request, group *record) (any, int, error) {
	mask := r.URL.Query().Get("updateMask")
	if mask == "" {
		return nil, 0, cloudIdentityInvalid("Request contains an invalid argument.", "", false)
	}
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	fields := map[string]bool{}
	for field := range strings.SplitSeq(mask, ",") {
		switch field {
		case "displayName":
			fields["display_name"] = true
		case "display_name", "description", "labels":
			fields[field] = true
		case "groupKey", "group_key":
			if strings.Contains(mask, ",") {
				return nil, 0, cloudIdentityInvalid("input fields specified are not valid, e.g. resource.group_key can not be specified with other fields", "", true)
			}
			key, _ := body["groupKey"].(map[string]any)
			if str(key, "id") == "" {
				return nil, 0, cloudIdentityInvalid("Error(1001): Entity Id must be set.", "resource.group_key.id", true)
			}
			return nil, 0, unsupported("Cloud Identity groupKey updates are not modeled")
		default:
			return nil, 0, bad("invalid updateMask field: " + field)
		}
	}
	if err := checkInputFields(body, "cloudidentity:Group"); err != nil {
		return nil, 0, err
	}
	labels := group.labels
	if fields["labels"] {
		raw, ok := body["labels"].(map[string]any)
		if !ok || len(raw) == 0 {
			return nil, 0, cloudIdentityInvalid("resource.labels not found", "", true)
		}
		labels = make(map[string]string, len(raw))
		for key, value := range raw {
			if key != discussionLabel && key != securityLabel {
				if key == "cloudidentity.googleapis.com/groups.locked" || key == "cloudidentity.googleapis.com/groups.dynamic" || key == "system/groups/external" {
					return nil, 0, unsupported("group label is not modeled: " + key)
				}
				return nil, 0, cloudIdentityInvalid("Error(2013): Group label key '"+key+"' is invalid. ", "resource.labels", true)
			}
			text, ok := value.(string)
			if !ok || text != "" {
				return nil, 0, cloudIdentityInvalid("Error(2014): Group label value '"+text+"' is invalid.", "resource.labels", true)
			}
			labels[key] = text
		}
		if _, ok := labels[discussionLabel]; !ok {
			return nil, 0, cloudIdentityInvalid("resource.labels only supports adding cloudidentity.googleapis.com/groups.security label to a group with cloudidentity.googleapis.com/groups.discussion_forum or cloudidentity.googleapis.com/groups.non_emailable label", "", true)
		}
		if _, wasSecurity := group.labels[securityLabel]; wasSecurity {
			if _, stillSecurity := labels[securityLabel]; !stillSecurity {
				return nil, 0, cloudIdentityInvalid("Error(2022): Removing labels is not supported.", "resource.labels", true)
			}
		}
		if _, security := labels[securityLabel]; security {
			if err := d.validateSecurityMembers(group); err != nil {
				return nil, 0, err
			}
		}
	}
	name, description := str(group.data, "name"), str(group.data, "description")
	if fields["display_name"] {
		if value, ok := body["displayName"]; ok && value != nil {
			var valid bool
			name, valid = value.(string)
			if !valid {
				return nil, 0, bad("invalid displayName")
			}
		} else {
			name = ""
		}
	}
	if fields["description"] {
		if value, ok := body["description"]; ok && value != nil {
			var valid bool
			description, valid = value.(string)
			if !valid {
				return nil, 0, bad("invalid description")
			}
		} else {
			description = ""
		}
	}
	oldName, oldDescription := str(group.data, "name"), str(group.data, "description")
	group.labels = labels
	group.data["name"], group.data["description"] = name, description
	group.updatedAt = now()
	group.data["etag"] = etag(str(group.data, "id"), d.idRevision())
	if name != oldName {
		d.recordActivityLocked("CHANGE_GROUP_NAME", "GROUP", group.domain, str(group.data, "id"), "", "", "")
	}
	if description != oldDescription {
		d.recordActivityLocked("CHANGE_GROUP_DESCRIPTION", "GROUP", group.domain, str(group.data, "id"), "", "", "")
	}
	response := cloudIdentityGroup(group)
	// Live patches return a typed Group with an empty groupKey. A fresh get
	// supplies the address and additionalGroupKeys; clients must read it back.
	response["groupKey"] = object{}
	delete(response, "additionalGroupKeys")
	response["@type"] = "type.googleapis.com/google.apps.cloudidentity.groups.v1.Group"
	return object{"done": true, "response": response}, http.StatusOK, nil
}

func (d *Directory) validateSecurityMembers(group *record) error {
	for _, member := range group.members {
		if str(member.data, "type") == "GROUP" {
			child := d.groups[str(member.data, "id")]
			if child == nil || child.customer != group.customer {
				return cloudIdentitySecurityPrecondition(str(group.data, "id"))
			}
			if _, security := child.labels[securityLabel]; !security {
				return cloudIdentitySecurityPrecondition(str(group.data, "id"))
			}
		} else if d.users[str(member.data, "id")] == nil {
			return unsupported("Google-account association for external security-group members is not modeled")
		}
	}
	return nil
}

var cloudIdentityID = regexp.MustCompile(`^0[a-z0-9]{14}$`)
var localGroupID = regexp.MustCompile(`^[1-9][0-9]*$`)

type cloudIdentityError struct {
	*apiError
	field   string
	detail  bool
	details []object
}

func (e *cloudIdentityError) Unwrap() error { return e.apiError }
func cloudIdentityInvalid(message, field string, detail bool) error {
	return &cloudIdentityError{apiError: &apiError{status: 400, reason: "badRequest", text: message, googleStatus: "INVALID_ARGUMENT"}, field: field, detail: detail}
}
func cloudIdentityDenied(resource string) error {
	return &cloudIdentityError{apiError: &apiError{status: 403, reason: "forbidden", text: "Error(2028): Permission denied for resource " + resource + " (or it may not exist).", googleStatus: "PERMISSION_DENIED"}}
}
func cloudIdentityGroupDenied(name string) error {
	message := "Error(2017): Permission denied for group resource '" + name + "' (or it may not exist)."
	return &cloudIdentityError{apiError: &apiError{status: 403, reason: "forbidden", text: message, googleStatus: "PERMISSION_DENIED"}, details: []object{{"@type": "type.googleapis.com/google.rpc.ResourceInfo", "description": message, "owner": "domain:cloudidentity.googleapis.com", "resourceName": name, "resourceType": "cloudidentity.googleapis.com/Group"}}}
}
func cloudIdentitySecurityPrecondition(id string) error {
	return &cloudIdentityError{apiError: &apiError{status: 400, reason: "failedPrecondition", text: "Error(2021): Group 'groups/" + id + "' has one or more child groups that are not Security Groups in your organization.", googleStatus: "FAILED_PRECONDITION"}}
}
