package directory

import (
	"maps"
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
		member := d.findMember(group, path[0])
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
	return nil, 0, errRouteNotFound
}

func findMember(group *record, key string) *record {
	if member := group.members[key]; member != nil {
		return member
	}
	for _, member := range group.members {
		if memberEmailMatches(member, key) {
			return member
		}
	}
	return nil
}

func (d *Directory) findMember(group *record, key string) *record {
	if member := group.members[key]; member != nil {
		return member
	}
	for _, kind := range []string{"user", "group"} {
		owner, err := d.lookup(kind, key)
		if err == nil && owner.customer == group.customer {
			if member := memberForOwner(group, owner, kind); member != nil {
				return member
			}
		}
	}
	return findMember(group, key)
}

func memberForOwner(group, owner *record, kind string) *record {
	if member := group.members[str(owner.data, "id")]; member != nil {
		return member
	}
	// Older email-only members keep their stored membership IDs when a
	// Directory user is later modeled. Resolve them without rekeying.
	if kind == "user" {
		for _, address := range userMembershipAddresses(group, owner) {
			if member := findMember(group, address); isUserMember(member) {
				return member
			}
		}
	}
	return nil
}

// Email-only rows can match a user within the same customer. Lookup tries
// the primary address before aliases.
func userMembershipAddresses(group, user *record) []string {
	if group.customer != user.customer {
		return nil
	}
	return append([]string{primaryEmail(user)}, user.aliases...)
}

func isUserMember(member *record) bool {
	return member != nil && str(member.data, "type") == "USER"
}

func memberEmailMatches(member *record, address string) bool {
	return strings.EqualFold(str(member.data, "email"), address)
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
			address = primaryEmail(ownerRecord)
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
	if d.findMember(group, address) != nil {
		return nil, 0, conflict("Member already exists.")
	}
	if id == "" {
		id = d.id()
	}
	if group.members[id] != nil {
		return nil, 0, conflict("Member already exists.")
	}
	data := object{
		"kind": "admin#directory#member", "id": id, "email": address,
		"role": role, "type": memberType, "status": "ACTIVE", "etag": etag(id, d.idRevision()),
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
	seenEmails := map[string]bool{}
	add := func(member *record) {
		address := strings.ToLower(str(member.data, "email"))
		if seenEmails[address] {
			return
		}
		// Mark before filtering so a direct membership shadows derived roles.
		seenEmails[address] = true
		if len(roles) > 0 && !roles[str(member.data, "role")] {
			return
		}
		data := clone(member.data)
		delete(data, "delivery_settings")
		items = append(items, data)
	}
	for _, id := range slices.Sorted(maps.Keys(group.members)) {
		add(group.members[id])
	}
	if q.Get("includeDerivedMembership") == "true" {
		seen := map[string]bool{}
		for _, id := range slices.Sorted(maps.Keys(group.members)) {
			if str(group.members[id].data, "type") == "GROUP" {
				d.collectDerived(id, seen, add)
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

func (d *Directory) collectDerived(id string, seen map[string]bool, add func(*record)) {
	if seen[id] {
		return
	}
	seen[id] = true
	group := d.groups[id]
	if group == nil {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(group.members)) {
		member := group.members[id]
		add(member)
		if str(member.data, "type") == "GROUP" {
			d.collectDerived(id, seen, add)
		}
	}
}

func (d *Directory) hasMember(group *record, key string) (any, int, error) {
	return object{"isMember": d.reachesMember(str(group.data, "id"), key, map[string]bool{})}, 200, nil
}

func (d *Directory) reachesMember(groupID, key string, seen map[string]bool) bool {
	if seen[groupID] {
		return false
	}
	seen[groupID] = true
	group := d.groups[groupID]
	if group == nil {
		return false
	}
	if d.findMember(group, key) != nil {
		return true
	}
	for id, member := range group.members {
		if str(member.data, "type") == "GROUP" && d.reachesMember(id, key, seen) {
			return true
		}
	}
	return false
}
