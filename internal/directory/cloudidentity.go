package directory

import (
	"net/http"
	"strings"
	"unicode/utf8"
)

const discussionLabel = "cloudidentity.googleapis.com/groups.discussion_forum"
const securityLabel = "cloudidentity.googleapis.com/groups.security"

// ServeCloudIdentityHTTP implements Cloud Identity v1 group lookup/get and the
// documented display_name, description, and labels patch masks.
func (d *Directory) ServeCloudIdentityHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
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
			err = bad("groupKey.id is required")
			break
		}
		// EntityKey.id is an email address for a Google-managed group. A
		// Directory resource ID is not an interchangeable lookup key.
		if _, _, emailErr := email(key); emailErr != nil {
			err = bad("groupKey.id must be a group email address")
			break
		}
		group, lookupErr := d.lookup("group", key)
		err = lookupErr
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
			err = missing("group not found")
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
	if len(group.aliases) > 0 {
		keys := make([]object, 0, len(group.aliases))
		for _, alias := range group.aliases {
			keys = append(keys, object{"id": alias})
		}
		data["additionalGroupKeys"] = keys
	}
	return data
}

func (d *Directory) patchCloudIdentityGroup(r *http.Request, group *record) (any, int, error) {
	mask := r.URL.Query().Get("updateMask")
	if mask == "" {
		return nil, 0, bad("updateMask is required")
	}
	fields := map[string]bool{}
	for field := range strings.SplitSeq(mask, ",") {
		switch field {
		case "display_name", "description", "labels":
			fields[field] = true
		default:
			return nil, 0, bad("invalid updateMask field: " + field)
		}
	}
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	if err := checkInputFields(body, "cloudidentity:Group"); err != nil {
		return nil, 0, err
	}
	labels := group.labels
	if fields["labels"] {
		raw, ok := body["labels"].(map[string]any)
		if !ok {
			return nil, 0, bad("labels are required")
		}
		labels = make(map[string]string, len(raw))
		for key, value := range raw {
			if key != discussionLabel && key != securityLabel {
				if key == "cloudidentity.googleapis.com/groups.locked" || key == "cloudidentity.googleapis.com/groups.dynamic" || key == "system/groups/external" {
					return nil, 0, unsupported("group label is not modeled: " + key)
				}
				return nil, 0, bad("invalid group label: " + key)
			}
			text, ok := value.(string)
			if !ok || text != "" {
				return nil, 0, bad("group labels must have empty string values")
			}
			labels[key] = text
		}
		if _, ok := labels[discussionLabel]; !ok {
			return nil, 0, bad("discussion_forum label is required")
		}
		if _, wasSecurity := group.labels[securityLabel]; wasSecurity {
			if _, stillSecurity := labels[securityLabel]; !stillSecurity {
				return nil, 0, bad("security label cannot be removed")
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
			if !valid || utf8.RuneCountInString(description) > 4096 {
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
	response["@type"] = "type.googleapis.com/google.apps.cloudidentity.groups.v1.Group"
	return object{"name": "operations/" + d.id(), "done": true, "response": response}, http.StatusOK, nil
}

func (d *Directory) validateSecurityMembers(group *record) error {
	for _, member := range group.members {
		if str(member.data, "type") == "GROUP" {
			child := d.groups[str(member.data, "id")]
			if child == nil || child.customer != group.customer {
				return bad("security groups may only contain same-organization security groups")
			}
			if _, security := child.labels[securityLabel]; !security {
				return bad("member groups must be security groups")
			}
		}
	}
	return nil
}
