package directory

import (
	"net/http"
	"slices"
	"strings"
)

func (d *Directory) membersRoute(r *http.Request, group *record, path []string) (any, int, error) {
	if len(path) == 0 {
		switch r.Method {
		case http.MethodPost:
			return d.insertMember(r, group)
		case http.MethodGet:
			return d.listMembers(r, group)
		}
	}
	if len(path) == 1 {
		member := findMember(group, path[0])
		if member == nil {
			if owner, ok := d.emails[strings.ToLower(path[0])]; ok {
				member = group.members[owner.id]
			}
		}
		if member == nil {
			return nil, 0, missing("Resource Not Found: memberKey")
		}
		switch r.Method {
		case http.MethodGet:
			data := clone(member.data)
			if str(data, "delivery_settings") == "" {
				data["delivery_settings"] = "ALL_MAIL"
			}
			return data, 200, nil
		case http.MethodPut, http.MethodPatch:
			return d.changeMember(r, group, member)
		case http.MethodDelete:
			delete(group.members, str(member.data, "id"))
			d.refreshCount(group)
			d.recordActivityLocked("REMOVE_GROUP_MEMBER", "GROUP_MEMBER", group.domain, str(group.data, "id"), "", "", "")
			return nil, 204, nil
		}
	}
	return nil, 0, missing("route not found")
}

func findMember(group *record, key string) *record {
	if member := group.members[key]; member != nil {
		return member
	}
	for _, member := range group.members {
		if strings.EqualFold(str(member.data, "email"), key) {
			return member
		}
	}
	return nil
}

func (d *Directory) refreshMemberEmail(id, address string) {
	for _, group := range d.groups {
		if member := group.members[id]; member != nil {
			member.data["email"] = address
			member.data["etag"] = etag(id, d.next)
		}
	}
}

func validRole(role string) bool {
	return role == "OWNER" || role == "MANAGER" || role == "MEMBER"
}

func validDelivery(value string) bool {
	return slices.Contains([]string{"ALL_MAIL", "DAILY", "DIGEST", "DISABLED", "NONE"}, value)
}

func (d *Directory) insertMember(r *http.Request, group *record) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	requestedType := str(body, "type")
	if raw, ok := body["type"]; ok && raw != nil {
		if _, valid := raw.(string); !valid {
			return nil, 0, bad("invalid member type")
		}
	}
	if requestedType == "CUSTOMER" {
		return nil, 0, unsupported("customer-wide group memberships are not implemented")
	}
	if requestedType != "" && requestedType != "USER" && requestedType != "GROUP" {
		return nil, 0, bad("invalid member type")
	}
	address, _, err := email(str(body, "email"))
	if err != nil {
		return nil, 0, err
	}
	if findMember(group, address) != nil {
		return nil, 0, conflict("Member already exists.")
	}
	role := str(body, "role")
	if raw, ok := body["role"]; ok && raw != nil {
		if _, valid := raw.(string); !valid {
			return nil, 0, bad("invalid member role")
		}
	}
	if role == "" {
		role = "MEMBER"
	}
	if !validRole(role) {
		return nil, 0, bad("Invalid value for: " + role + " is not a valid value")
	}
	delivery := str(body, "delivery_settings")
	if raw, ok := body["delivery_settings"]; ok && raw != nil {
		if _, valid := raw.(string); !valid {
			return nil, 0, bad("invalid delivery_settings")
		}
	}
	if delivery != "" && !validDelivery(delivery) {
		return nil, 0, bad("Invalid value for: " + delivery + " is not a valid value")
	}
	memberType, id := "USER", ""
	if owner, ok := d.emails[address]; ok {
		ownerRecord := d.users[owner.id]
		if owner.kind == "group" {
			ownerRecord = d.groups[owner.id]
		}
		if ownerRecord != nil && ownerRecord.customer == group.customer && !ownerRecord.deleted {
			memberType, id = strings.ToUpper(owner.kind), owner.id
		}
	}
	if requestedType != "" && requestedType != memberType {
		if id == "" && requestedType == "GROUP" {
			return nil, 0, unsupported("external group identity and security labels are not modeled")
		}
		return nil, 0, bad("member type does not match the modeled identity")
	}
	if id == "" {
		if _, security := group.labels[securityLabel]; security {
			return nil, 0, unsupported("Google-account association for external security-group members is not modeled")
		}
	}
	if memberType == "GROUP" {
		if _, security := group.labels[securityLabel]; security {
			if _, childSecurity := d.groups[id].labels[securityLabel]; !childSecurity {
				return nil, 0, bad("member groups must be security groups")
			}
		}
		if id == str(group.data, "id") {
			return nil, 0, cycle("Cyclic memberships not allowed: " + str(group.data, "email"))
		}
		if d.reaches(id, str(group.data, "id"), map[string]bool{}) {
			return nil, 0, cycle("Condition not met")
		}
	}
	if id == "" {
		id = d.id()
	}
	if group.members[id] != nil {
		return nil, 0, conflict("Member already exists.")
	}
	data := object{
		"kind": "admin#directory#member", "id": id, "email": address,
		"role": role, "type": memberType, "status": "ACTIVE", "etag": etag(id, d.next),
	}
	if delivery != "" {
		data["delivery_settings"] = delivery
	}
	group.members[id] = &record{data: data}
	d.refreshCount(group)
	d.recordActivityLocked("ADD_GROUP_MEMBER", "GROUP_MEMBER", group.domain, str(group.data, "id"), "", "", "")
	return clone(data), 200, nil
}

func (d *Directory) reaches(from, target string, seen map[string]bool) bool {
	if from == target {
		return true
	}
	if seen[from] {
		return false
	}
	seen[from] = true
	group := d.groups[from]
	if group == nil {
		return false
	}
	for id, member := range group.members {
		if str(member.data, "type") == "GROUP" && d.reaches(id, target, seen) {
			return true
		}
	}
	return false
}

func (d *Directory) changeMember(r *http.Request, group, member *record) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	if raw, ok := body["role"]; ok {
		role, valid := raw.(string)
		if !valid || !validRole(role) {
			return nil, 0, bad("Invalid value for: " + role + " is not a valid value")
		}
	}
	if raw, ok := body["delivery_settings"]; ok {
		value, valid := raw.(string)
		if !valid || !validDelivery(value) {
			return nil, 0, bad("Invalid value for: " + value + " is not a valid value")
		}
	}
	oldRole, oldDelivery := str(member.data, "role"), str(member.data, "delivery_settings")
	if raw, ok := body["role"]; ok {
		member.data["role"] = raw.(string)
	}
	if raw, ok := body["delivery_settings"]; ok {
		member.data["delivery_settings"] = raw.(string)
	}
	member.data["etag"] = etag(str(member.data, "id"), d.idRevision())
	d.refreshCount(group)
	if str(member.data, "role") != oldRole || str(member.data, "delivery_settings") != oldDelivery {
		d.recordActivityLocked("UPDATE_GROUP_MEMBER", "GROUP_MEMBER", group.domain, str(group.data, "id"), "", "", "")
	}
	return clone(member.data), 200, nil
}

func (d *Directory) listMembers(r *http.Request, group *record) (any, int, error) {
	q := r.URL.Query()
	items := make([]object, 0, len(group.members))
	roles := map[string]bool{}
	if value := q.Get("roles"); value != "" {
		for role := range strings.SplitSeq(value, ",") {
			role = strings.TrimSpace(role)
			if !validRole(role) {
				return nil, 0, bad("invalid roles")
			}
			roles[role] = true
		}
	}
	for _, member := range group.members {
		if len(roles) > 0 && !roles[str(member.data, "role")] {
			continue
		}
		data := clone(member.data)
		delete(data, "delivery_settings")
		items = append(items, data)
	}
	if q.Get("includeDerivedMembership") == "true" {
		seen := map[string]bool{}
		for _, member := range group.members {
			if str(member.data, "type") == "GROUP" {
				d.collectDerived(str(member.data, "id"), seen, &items, roles)
			}
		}
	}
	sortItems(items, "email", false)
	items, next, err := page(items, q, 200)
	if err != nil {
		return nil, 0, err
	}
	result := object{"kind": "admin#directory#members", "members": items}
	if next != "" {
		result["nextPageToken"] = next
	}
	return result, 200, nil
}

func (d *Directory) collectDerived(id string, seen map[string]bool, items *[]object, roles map[string]bool) {
	if seen[id] {
		return
	}
	seen[id] = true
	group := d.groups[id]
	if group == nil {
		return
	}
	for _, member := range group.members {
		if len(roles) == 0 || roles[str(member.data, "role")] {
			*items = append(*items, clone(member.data))
		}
		if str(member.data, "type") == "GROUP" {
			d.collectDerived(str(member.data, "id"), seen, items, roles)
		}
	}
}

func (d *Directory) hasMember(group *record, key string) (any, int, error) {
	if findMember(group, key) != nil {
		return object{"isMember": true}, 200, nil
	}
	memberID := key
	if owner, ok := d.emails[strings.ToLower(key)]; ok {
		memberID = owner.id
	}
	if group.members[memberID] != nil {
		return object{"isMember": true}, 200, nil
	}
	for _, member := range group.members {
		if str(member.data, "type") == "GROUP" && d.reachesMember(str(member.data, "id"), memberID, map[string]bool{}) {
			return object{"isMember": true}, 200, nil
		}
	}
	return object{"isMember": false}, 200, nil
}

func (d *Directory) reachesMember(groupID, memberID string, seen map[string]bool) bool {
	if seen[groupID] {
		return false
	}
	seen[groupID] = true
	group := d.groups[groupID]
	if group == nil {
		return false
	}
	if group.members[memberID] != nil {
		return true
	}
	if findMember(group, memberID) != nil {
		return true
	}
	for id, member := range group.members {
		if str(member.data, "type") == "GROUP" && d.reachesMember(id, memberID, seen) {
			return true
		}
	}
	return false
}
