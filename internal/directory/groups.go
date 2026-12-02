package directory

import (
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

func (d *Directory) groupsRoute(r *http.Request, path []string) (any, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(path) == 1 && path[0] == "" {
		path = nil
	}
	if len(path) == 0 {
		switch r.Method {
		case http.MethodPost:
			return d.insertGroup(r)
		case http.MethodGet:
			return d.listGroups(r)
		}
	}
	if len(path) >= 1 {
		group, err := d.lookup("group", path[0])
		if err != nil {
			return nil, 0, err
		}
		if len(path) == 1 {
			switch r.Method {
			case http.MethodGet:
				return groupView(group), 200, nil
			case http.MethodPatch, http.MethodPut:
				return d.changeGroup(r, group)
			case http.MethodDelete:
				return d.deleteGroup(group)
			}
		}
		if len(path) >= 2 {
			switch path[1] {
			case "aliases":
				return d.aliasesRoute(r, "group", group, path[2:])
			case "members":
				return d.membersRoute(r, group, path[2:])
			case "hasMember":
				if len(path) == 3 && r.Method == http.MethodGet {
					return d.hasMember(group, path[2])
				}
			}
		}
	}
	return nil, 0, missing("route not found")
}

func (d *Directory) insertGroup(r *http.Request) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	address, domain, err := email(str(body, "email"))
	if err != nil {
		return nil, 0, err
	}
	if d.configured != "" && domain != d.configured {
		return nil, 0, bad("group is outside configured organization")
	}
	// Discovery requires only email; Google's handling of an omitted name is
	// unverified. An explicit empty name is rejected like the recorded live PATCH.
	if _, ok := body["name"]; !ok {
		return nil, 0, unsupported("creating a group without a name is not implemented")
	}
	if str(body, "name") == "" {
		return nil, 0, bad("Invalid Input: groupName")
	}
	description, hasDescription := body["description"].(string)
	if utf8.RuneCountInString(description) > 4096 {
		return nil, 0, bad("group description exceeds 4096 characters")
	}
	if _, exists := d.emails[address]; exists {
		return nil, 0, conflict("Entity already exists.")
	}
	id := d.id()
	data := object{
		"id": id, "email": address, "name": str(body, "name"),
		"kind": "admin#directory#group", "etag": etag(id, d.next),
		"directMembersCount": "0", "aliases": []string{}, "adminCreated": true,
	}
	if hasDescription {
		data["description"] = description
	}
	if external, ok := body["externalIds"].([]any); ok {
		data["externalIds"] = external
	}
	createdAt := now()
	group := &record{data: data, domain: domain, customer: customer(domain), members: make(map[string]*record), settings: newGroupSettings(), labels: map[string]string{discussionLabel: ""}, createdAt: createdAt, updatedAt: createdAt}
	d.groups[id] = group
	d.emails[address] = ref{"group", id}
	if d.primary == "" {
		d.primary = domain
	}
	d.recordActivityLocked("CREATE_GROUP", "GROUP", domain, id, "", "", "")
	return groupView(group), 200, nil
}

func (d *Directory) changeGroup(r *http.Request, group *record) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	// The live Directory PATCH endpoint coerces a numeric description to a
	// string and ignores an incorrectly shaped externalIds value.
	if number, ok := body["description"].(float64); ok {
		body["description"] = strconv.FormatFloat(number, 'f', -1, 64)
	}
	for _, key := range []string{"name", "description"} {
		if value, ok := body[key]; ok {
			if value == nil && key == "description" {
				continue
			}
			s, valid := value.(string)
			if key == "description" && valid && utf8.RuneCountInString(s) > 4096 {
				return nil, 0, bad("group description exceeds 4096 characters")
			}
			if key == "name" && valid && s == "" {
				return nil, 0, bad("Invalid Input: groupName")
			}
			if !valid {
				return nil, 0, bad("invalid " + key)
			}
		}
	}
	address := str(group.data, "email")
	oldName, oldDescription := str(group.data, "name"), str(group.data, "description")
	if raw, ok := body["email"]; ok {
		value, valid := raw.(string)
		if !valid {
			return nil, 0, bad("invalid email")
		}
		newAddress, domain, err := email(value)
		if err != nil {
			return nil, 0, err
		}
		if domain != group.domain {
			return nil, 0, bad("group cannot move to another customer")
		}
		if newAddress != address {
			if _, exists := d.emails[newAddress]; exists {
				return nil, 0, conflict("Entity already exists.")
			}
			// Live Directory retains the former primary address as a group
			// alias after an email rename. Both Directory and Settings resolve it.
			group.aliases = append(group.aliases, address)
			slices.Sort(group.aliases)
			group.data["aliases"] = slices.Clone(group.aliases)
			d.emails[newAddress] = ref{"group", str(group.data, "id")}
			group.data["email"] = newAddress
		}
	}
	for _, key := range []string{"name", "description"} {
		if value, ok := body[key]; ok {
			if value == nil && key == "description" {
				continue
			}
			s := value.(string)
			group.data[key] = s
		}
	}
	if value, ok := body["externalIds"]; ok {
		if value == nil {
			delete(group.data, "externalIds")
		} else if _, valid := value.([]any); valid {
			group.data["externalIds"] = value
		}
	}
	group.data["etag"] = etag(str(group.data, "id"), d.idRevision())
	group.updatedAt = now()
	if str(group.data, "email") != address {
		d.refreshMemberEmail(str(group.data, "id"), str(group.data, "email"))
	}
	if str(group.data, "email") != address {
		d.recordActivityLocked("CHANGE_GROUP_EMAIL", "GROUP", group.domain, str(group.data, "id"), "", "", "")
	}
	if str(group.data, "name") != oldName {
		d.recordActivityLocked("CHANGE_GROUP_NAME", "GROUP", group.domain, str(group.data, "id"), "", "", "")
	}
	if str(group.data, "description") != oldDescription {
		d.recordActivityLocked("CHANGE_GROUP_DESCRIPTION", "GROUP", group.domain, str(group.data, "id"), "", "", "")
	}
	return groupView(group), 200, nil
}

func (d *Directory) idRevision() uint64 { d.next++; return d.next }

func (d *Directory) deleteGroup(group *record) (any, int, error) {
	id := str(group.data, "id")
	d.recordActivityLocked("DELETE_GROUP", "GROUP", group.domain, id, "", "", "")
	delete(d.emails, str(group.data, "email"))
	for _, alias := range group.aliases {
		delete(d.emails, alias)
	}
	delete(d.groups, id)
	for _, other := range d.groups {
		if _, ok := other.members[id]; ok {
			delete(other.members, id)
			d.refreshCount(other)
		}
	}
	return nil, 204, nil
}

func (d *Directory) listGroups(r *http.Request) (any, int, error) {
	q := r.URL.Query()
	if err := validateGroupQuery(q.Get("query")); err != nil {
		return nil, 0, err
	}
	if order := q.Get("sortOrder"); order != "" && order != "ASCENDING" && order != "DESCENDING" {
		return nil, 0, bad("invalid sortOrder")
	}
	if orderBy := q.Get("orderBy"); orderBy != "" && orderBy != "email" {
		return nil, 0, bad("invalid orderBy")
	}
	var user *record
	var domain string
	var err error
	if key := q.Get("userKey"); key != "" {
		user, err = d.lookup("user", key)
		if err != nil {
			return nil, 0, err
		}
	}
	if q.Get("customer") == "" && q.Get("domain") == "" && user != nil {
		domain = user.domain
	} else {
		domain, err = d.tenant(q, "groups")
		if err != nil {
			return nil, 0, err
		}
	}
	items := make([]object, 0)
	for _, group := range d.groups {
		if group.domain != domain {
			continue
		}
		if user != nil {
			if userMembership(group, user) == nil {
				continue
			}
		}
		if !matchesQuery(group.data, q.Get("query")) {
			continue
		}
		items = append(items, groupView(group))
	}
	sortItems(items, "email", q.Get("sortOrder") == "DESCENDING")
	items, next, err := page(items, q, 200)
	if err != nil {
		return nil, 0, err
	}
	result := object{"kind": "admin#directory#groups", "groups": items}
	if next != "" {
		result["nextPageToken"] = next
	}
	return result, 200, nil
}

func groupView(group *record) object {
	data := clone(group.data)
	if len(group.aliases) == 0 {
		delete(data, "aliases")
	}
	if str(data, "directMembersCount") == "0" {
		delete(data, "directMembersCount")
	}
	return data
}

var groupQueryPattern = regexp.MustCompile(`^(email|name):('[^']*'|"[^"]*"|[^\s]+)$`)

func validateGroupQuery(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if !groupQueryPattern.MatchString(strings.TrimSpace(raw)) || strings.Contains(raw, "*") {
		return unsupported("only simple email/name substring queries are implemented")
	}
	return nil
}

func matchesQuery(data object, query string) bool {
	query = strings.TrimSpace(query)
	if query == "" {
		return true
	}
	key, value, ok := strings.Cut(query, ":")
	if !ok {
		return false
	}
	value = unquoteQuery(value)
	return strings.Contains(strings.ToLower(str(data, key)), strings.ToLower(value))
}

func unquoteQuery(value string) string {
	if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[0] == value[len(value)-1] {
		return value[1 : len(value)-1]
	}
	return value
}

func (d *Directory) refreshCount(group *record) {
	group.data["directMembersCount"] = strconv.Itoa(len(group.members))
	group.data["etag"] = etag(str(group.data, "id"), d.idRevision())
}
