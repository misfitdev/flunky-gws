package directory

import (
	"encoding/hex"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

func (d *Directory) usersRoute(r *http.Request, path []string) (any, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(path) == 1 && path[0] == "" {
		path = nil
	}
	if len(path) == 0 {
		switch r.Method {
		case http.MethodPost:
			return d.insertUser(r)
		case http.MethodGet:
			return d.listUsers(r)
		}
	}
	if len(path) >= 1 {
		if len(path) == 1 && path[0] == "watch" && r.Method == http.MethodPost {
			if event := r.URL.Query().Get("event"); event != "" && !slices.Contains([]string{"add", "delete", "makeAdmin", "undelete", "update"}, event) {
				return nil, 0, bad("invalid watch event")
			}
			return d.registerWatchLocked(r, "users", "", "", "")
		}
		if len(path) == 2 && path[1] == "undelete" && r.Method == http.MethodPost {
			return d.undeleteUser(r, path[0])
		}
		// Classify unmodeled subresources (tokens, asps, verification codes)
		// before resolving the user so the status does not depend on state.
		if len(path) >= 2 && !slices.Contains([]string{"aliases", "photos", "makeAdmin", "signOut"}, path[1]) {
			return nil, 0, missing("route not found")
		}
		user, err := d.lookup("user", path[0])
		if err != nil {
			return nil, 0, err
		}
		if len(path) == 1 {
			switch r.Method {
			case http.MethodGet:
				q := r.URL.Query()
				if view := q.Get("viewType"); view != "" && view != "admin_view" {
					return nil, 0, &apiError{status: 501, reason: "notImplemented", text: "domain_public view is not implemented"}
				}
				if projection := q.Get("projection"); projection != "" && projection != "basic" && projection != "custom" && projection != "full" {
					return nil, 0, bad("invalid projection")
				}
				return projectUser(user.data, r.URL.Query()), 200, nil
			case http.MethodPatch, http.MethodPut:
				return d.changeUser(r, user)
			case http.MethodDelete:
				return d.deleteUser(user)
			}
		}
		if len(path) >= 2 {
			switch path[1] {
			case "aliases":
				if len(path) == 3 && path[2] == "watch" && r.Method == http.MethodPost {
					if event := r.URL.Query().Get("event"); event != "" && event != "add" && event != "delete" {
						return nil, 0, bad("invalid watch event")
					}
					return d.registerWatchLocked(r, "aliases", "", "", str(user.data, "id"))
				}
				return d.aliasesRoute(r, "user", user, path[2:])
			case "photos":
				if len(path) == 3 && path[2] == "thumbnail" {
					return d.photoRoute(r, user)
				}
			case "makeAdmin":
				if len(path) == 2 && r.Method == http.MethodPost {
					return d.makeAdmin(r, user)
				}
			case "signOut":
				if len(path) == 2 && r.Method == http.MethodPost {
					return nil, 204, nil
				}
			}
		}
	}
	return nil, 0, missing("route not found")
}

var userOutputOnly = []string{
	"id", "kind", "etag", "customerId", "aliases", "nonEditableAliases",
	"isAdmin", "isDelegatedAdmin", "isGuestUser", "guestAccountInfo", "isMailboxSetup", "lastLoginTime", "creationTime",
	"deletionTime", "suspensionTime", "suspensionReason", "archivalTime", "thumbnailPhotoUrl",
	"thumbnailPhotoEtag", "agreedToTerms", "isEnforcedIn2Sv", "isEnrolledIn2Sv",
}

func writableUser(body object) object {
	value := clone(body)
	for _, key := range userOutputOnly {
		delete(value, key)
	}
	delete(value, "password")
	delete(value, "hashFunction")
	return value
}

func validUserName(value any) bool {
	name, ok := value.(map[string]any)
	if !ok {
		return false
	}
	given, givenOK := name["givenName"].(string)
	family, familyOK := name["familyName"].(string)
	return givenOK && familyOK && given != "" && family != "" && utf8.RuneCountInString(given) <= 60 && utf8.RuneCountInString(family) <= 60
}

func computeFullName(data object) {
	if name, ok := data["name"].(map[string]any); ok {
		name["fullName"] = strings.TrimSpace(str(name, "givenName") + " " + str(name, "familyName"))
	}
}

func validatePassword(body object, required bool) error {
	if hash, ok := body["hashFunction"]; ok {
		if _, valid := hash.(string); !valid {
			return bad("invalid hashFunction")
		}
	}
	raw, present := body["password"]
	if !present || raw == nil {
		if required {
			return bad("password is required")
		}
		if str(body, "hashFunction") != "" {
			return bad("hashFunction requires a password")
		}
		return nil
	}
	password, ok := raw.(string)
	if !ok {
		return bad("invalid password")
	}
	hash := str(body, "hashFunction")
	switch hash {
	case "":
		if len(password) < 8 || len(password) > 100 {
			return bad("password must contain 8 to 100 ASCII characters")
		}
		for _, ch := range password {
			if ch > 127 {
				return bad("password must contain ASCII characters")
			}
		}
	case "MD5", "SHA-1":
		want := 32
		if hash == "SHA-1" {
			want = 40
		}
		if len(password) != want {
			return bad("invalid password hash")
		}
		if _, err := hex.DecodeString(password); err != nil {
			return bad("invalid password hash")
		}
	case "crypt":
		return unsupported("crypt password validation is not implemented")
	default:
		return bad("invalid hashFunction")
	}
	return nil
}

func validUserNameChange(current object, value any, partial bool) bool {
	name, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for _, key := range []string{"givenName", "familyName"} {
		if raw, present := name[key]; present {
			if _, valid := raw.(string); !valid {
				return false
			}
		}
	}
	if !partial {
		return validUserName(name)
	}
	merged, _ := current["name"].(map[string]any)
	if merged == nil {
		merged = object{}
	} else {
		merged = clone(merged)
	}
	merge(merged, name)
	return validUserName(merged)
}

func (d *Directory) insertUser(r *http.Request) (any, int, error) {
	user, err := d.createUserLocked(r)
	if err != nil {
		return nil, 0, err
	}
	return user, http.StatusOK, nil
}

func (d *Directory) createUserLocked(r *http.Request) (object, error) {
	body, err := decode(r)
	if err != nil {
		return nil, err
	}
	address, domain, err := email(str(body, "primaryEmail"))
	if err != nil {
		return nil, err
	}
	if d.configured != "" && domain != d.configured {
		return nil, bad("user is outside configured organization")
	}
	if !validUserName(body["name"]) {
		return nil, bad("givenName and familyName are required")
	}
	if err := validatePassword(body, true); err != nil {
		return nil, err
	}
	for _, field := range []string{"archived", "suspended", "changePasswordAtNextLogin"} {
		if raw, ok := body[field]; ok {
			if _, valid := raw.(bool); !valid {
				return nil, bad("invalid " + field)
			}
		}
	}
	if _, exists := d.emails[address]; exists {
		return nil, conflict("email already exists")
	}
	if err := d.normalizeUserOrgPath(body, domain); err != nil {
		return nil, err
	}
	id := d.id()
	data := writableUser(body)
	computeFullName(data)
	data["id"] = id
	data["primaryEmail"] = address
	data["customerId"] = customer(domain)
	data["kind"] = "admin#directory#user"
	data["etag"] = etag(id, d.next)
	data["creationTime"] = now()
	data["aliases"] = []string{}
	data["isAdmin"] = false
	data["isMailboxSetup"] = false
	if _, ok := data["archived"]; !ok {
		data["archived"] = false
	}
	if _, ok := data["suspended"]; !ok {
		data["suspended"] = false
	}
	if data["archived"] == true {
		data["archivalTime"] = data["creationTime"]
	}
	if data["suspended"] == true {
		data["suspensionTime"] = data["creationTime"]
	}
	if str(data, "orgUnitPath") == "" {
		data["orgUnitPath"] = "/"
	}
	user := &record{data: data, domain: domain, customer: customer(domain)}
	d.users[id] = user
	d.emails[address] = ref{"user", id}
	if d.primary == "" {
		d.primary = domain
	}
	d.recordActivityLocked("CREATE_USER", "USER", domain, id, id, "add", "")
	return clone(data), nil
}

func (d *Directory) insertGuest(r *http.Request) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	address, _, err := email(str(body, "primaryGuestEmail"))
	if err != nil {
		return nil, 0, err
	}
	if _, exists := d.emails[address]; exists {
		return nil, 0, conflict("email already exists")
	}
	customerID := str(body, "customer")
	if customerID == "" || customerID == "my_customer" {
		customerID = customer(d.primary)
	}
	if !strings.HasPrefix(customerID, "C-") || strings.TrimPrefix(customerID, "C-") == "" {
		return nil, 0, bad("customer is required for guest creation")
	}
	if d.configured != "" && customerID != customer(d.configured) {
		return nil, 0, bad("unknown customer")
	}
	domain := strings.TrimPrefix(customerID, "C-")
	id := d.id()
	data := object{
		"kind": "admin#directory#user", "id": id, "etag": etag(id, d.next),
		"primaryEmail": address, "customerId": customerID, "creationTime": now(),
		"isGuestUser": true, "guestAccountInfo": object{"primaryGuestEmail": address},
		"aliases": []string{}, "archived": false, "suspended": false, "orgUnitPath": "/",
	}
	d.users[id] = &record{data: data, domain: domain, customer: customerID}
	d.emails[address] = ref{"user", id}
	d.recordActivityLocked("", "", domain, id, id, "add", "")
	return clone(data), 200, nil
}

func (d *Directory) changeUser(r *http.Request, user *record) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	newAddress := str(user.data, "primaryEmail")
	if raw, ok := body["primaryEmail"]; ok {
		value, valid := raw.(string)
		if !valid {
			return nil, 0, bad("invalid primaryEmail")
		}
		address, domain, err := email(value)
		if err != nil {
			return nil, 0, err
		}
		newAddress = address
		if address != str(user.data, "primaryEmail") {
			if user.data["isGuestUser"] == true {
				return nil, 0, unsupported("changing a guest primary email is not implemented")
			}
			if domain != user.domain {
				return nil, 0, bad("user cannot move to another customer")
			}
			if _, exists := d.emails[address]; exists {
				return nil, 0, conflict("email already exists")
			}
		}
	}
	if raw, ok := body["name"]; ok && !validUserNameChange(user.data, raw, true) {
		return nil, 0, bad("invalid name")
	}
	if err := validatePassword(body, false); err != nil {
		return nil, 0, err
	}
	for _, field := range []string{"archived", "suspended", "changePasswordAtNextLogin"} {
		if raw, ok := body[field]; ok {
			if _, valid := raw.(bool); !valid {
				return nil, 0, bad("invalid " + field)
			}
		}
	}
	if err := d.normalizeUserOrgPath(body, user.domain); err != nil {
		return nil, 0, err
	}
	value := writableUser(body)
	previous := clone(user.data)
	oldAddress := str(user.data, "primaryEmail")
	wasArchived := user.data["archived"] == true
	wasSuspended := user.data["suspended"] == true
	// Directory users.update explicitly supports patch semantics: omitted
	// profile fields are preserved for PUT as well as PATCH.
	merge(user.data, value)
	computeFullName(user.data)
	user.data["primaryEmail"] = newAddress
	if newAddress != oldAddress {
		user.aliases = append(user.aliases, oldAddress)
		slices.Sort(user.aliases)
		user.data["aliases"] = slices.Clone(user.aliases)
		d.emails[newAddress] = ref{"user", str(user.data, "id")}
	}
	if user.data["archived"] == true && !wasArchived {
		user.data["archivalTime"] = now()
	} else if user.data["archived"] != true {
		delete(user.data, "archivalTime")
	}
	if user.data["suspended"] == true && !wasSuspended {
		user.data["suspensionTime"] = now()
	} else if user.data["suspended"] != true {
		delete(user.data, "suspensionTime")
	}
	if newAddress != oldAddress || user.data["archived"] == true && !wasArchived || user.data["suspended"] == true && !wasSuspended {
		user.credentialEpoch++
	}
	user.data["etag"] = etag(str(user.data, "id"), d.idRevision())
	if newAddress != oldAddress {
		d.refreshMemberEmail(str(user.data, "id"), newAddress)
	}
	changed := false
	for key := range value {
		if !reflect.DeepEqual(previous[key], user.data[key]) {
			changed = true
			break
		}
	}
	if changed {
		name := ""
		switch {
		case !wasArchived && user.data["archived"] == true:
			name = "ARCHIVE_USER"
		case wasArchived && user.data["archived"] != true:
			name = "UNARCHIVE_USER"
		case !wasSuspended && user.data["suspended"] == true:
			name = "SUSPEND_USER"
		case wasSuspended && user.data["suspended"] != true:
			name = "UNSUSPEND_USER"
		case oldAddress != newAddress:
			name = "RENAME_USER"
		case previous["orgUnitPath"] != user.data["orgUnitPath"]:
			name = "MOVE_USER_TO_ORG_UNIT"
		}
		d.recordActivityLocked(name, "USER", user.domain, str(user.data, "id"), str(user.data, "id"), "update", "")
	}
	return clone(user.data), 200, nil
}

func (d *Directory) deleteUser(user *record) (any, int, error) {
	user.deleted = true
	user.credentialEpoch++
	user.data["deletionTime"] = now()
	user.data["etag"] = etag(str(user.data, "id"), d.idRevision())
	id := str(user.data, "id")
	// Same-customer groups can hold email-only rows for the primary address
	// and each alias; other customers reference the user by ID only.
	// EqualFold matches findMember; lowercasing differs for some Unicode.
	addresses := append([]string{primaryEmail(user)}, user.aliases...)
	matches := func(email string) bool {
		return slices.ContainsFunc(addresses, func(address string) bool { return strings.EqualFold(address, email) })
	}
	for _, group := range d.groups {
		removed := false
		for key, member := range group.members {
			if key == id || group.customer == user.customer && str(member.data, "type") == "USER" && matches(str(member.data, "email")) {
				delete(group.members, key)
				removed = true
			}
		}
		if removed {
			d.refreshCount(group)
		}
	}
	d.recordActivityLocked("DELETE_USER", "USER", user.domain, str(user.data, "id"), str(user.data, "id"), "delete", "")
	return nil, 204, nil
}

func (d *Directory) normalizeUserOrgPath(body object, domain string) error {
	if raw, ok := body["orgUnitPath"]; ok {
		path, valid := raw.(string)
		if !valid || !d.hasOrgUnit(domain, path) {
			return bad("invalid or unknown orgUnitPath")
		}
		body["orgUnitPath"] = cleanOrgPath(path)
	}
	return nil
}

func (d *Directory) undeleteUser(r *http.Request, key string) (any, int, error) {
	user := d.users[key]
	if user == nil || !user.deleted {
		return nil, 0, missing("deleted user not found")
	}
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	if err := d.normalizeUserOrgPath(body, user.domain); err != nil {
		return nil, 0, err
	}
	path := str(body, "orgUnitPath")
	if path == "" {
		path = cleanOrgPath(str(user.data, "orgUnitPath"))
		if !d.hasOrgUnit(user.domain, path) {
			return nil, 0, bad("orgUnitPath is required because the previous organizational unit was removed")
		}
	}
	user.data["orgUnitPath"] = path
	user.deleted = false
	delete(user.data, "deletionTime")
	user.data["etag"] = etag(key, d.idRevision())
	d.recordActivityLocked("UNDELETE_USER", "USER", user.domain, key, key, "undelete", "")
	return object{}, 200, nil
}

func (d *Directory) makeAdmin(r *http.Request, user *record) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	status, valid := body["status"].(bool)
	if !valid {
		return nil, 0, bad("status is required")
	}
	d.setAdminStatusLocked(user, status)
	return object{}, 200, nil
}

func (d *Directory) setAdminStatusLocked(user *record, status bool) {
	user.data["isAdmin"] = status
	user.data["etag"] = etag(str(user.data, "id"), d.idRevision())
	name := "REVOKE_ADMIN_PRIVILEGE"
	if status {
		name = "GRANT_ADMIN_PRIVILEGE"
	}
	d.recordActivityLocked(name, "USER", user.domain, str(user.data, "id"), str(user.data, "id"), "makeAdmin", "")
}

func (d *Directory) listUsers(r *http.Request) (any, int, error) {
	q := r.URL.Query()
	if err := validateUserQuery(q.Get("query")); err != nil {
		return nil, 0, err
	}
	if event := q.Get("event"); event != "" {
		return nil, 0, &apiError{status: 501, reason: "notImplemented", text: "event-filtered user lists are not implemented"}
	}
	if view := q.Get("viewType"); view != "" && view != "admin_view" {
		return nil, 0, &apiError{status: 501, reason: "notImplemented", text: "domain_public view is not implemented"}
	}
	if projection := q.Get("projection"); projection != "" && projection != "basic" && projection != "custom" && projection != "full" {
		return nil, 0, bad("invalid projection")
	}
	if order := q.Get("sortOrder"); order != "" && order != "ASCENDING" && order != "DESCENDING" {
		return nil, 0, bad("invalid sortOrder")
	}
	if orderBy := q.Get("orderBy"); orderBy != "" && orderBy != "email" && orderBy != "givenName" && orderBy != "familyName" {
		return nil, 0, bad("invalid orderBy")
	}
	if deleted := q.Get("showDeleted"); deleted != "" && deleted != "true" && deleted != "false" {
		return nil, 0, bad("invalid showDeleted")
	}
	domain, err := d.tenant(q, "users")
	if err != nil {
		return nil, 0, err
	}
	deleted := q.Get("showDeleted") == "true"
	items := make([]object, 0)
	for _, user := range d.users {
		if user.domain != domain || user.deleted != deleted {
			continue
		}
		if !matchesUserQuery(user.data, q.Get("query")) {
			continue
		}
		items = append(items, projectUser(user.data, q))
	}
	order := q.Get("orderBy")
	if order == "" || order == "email" {
		sortItems(items, "primaryEmail", q.Get("sortOrder") == "DESCENDING")
	} else {
		slices.SortFunc(items, func(a, b object) int {
			av, _ := a["name"].(map[string]any)
			bv, _ := b["name"].(map[string]any)
			field := "givenName"
			if order == "familyName" {
				field = "familyName"
			}
			v := strings.Compare(strings.ToLower(str(av, field)), strings.ToLower(str(bv, field)))
			if v == 0 {
				v = strings.Compare(str(a, "id"), str(b, "id"))
			}
			if q.Get("sortOrder") == "DESCENDING" {
				return -v
			}
			return v
		})
	}
	items, next, err := page(items, q, 100)
	if err != nil {
		return nil, 0, err
	}
	result := object{"kind": "admin#directory#users", "users": items}
	if next != "" {
		result["nextPageToken"] = next
	}
	return result, 200, nil
}

func projectUser(value object, q url.Values) object {
	out := clone(value)
	if q.Get("projection") == "basic" || q.Get("projection") == "" {
		delete(out, "customSchemas")
	}
	if q.Get("projection") == "custom" && q.Get("customFieldMask") != "" {
		schemas, _ := out["customSchemas"].(map[string]any)
		mask := map[string]bool{}
		for name := range strings.SplitSeq(q.Get("customFieldMask"), ",") {
			mask[strings.TrimSpace(name)] = true
		}
		for name := range schemas {
			if !mask[name] {
				delete(schemas, name)
			}
		}
	}
	return out
}

func matchesUserQuery(data object, query string) bool {
	query = strings.TrimSpace(query)
	if query == "" {
		return true
	}
	if value, ok := strings.CutPrefix(query, "email:"); ok {
		return strings.Contains(strings.ToLower(str(data, "primaryEmail")), strings.ToLower(unquoteQuery(value)))
	}
	key, value, ok := strings.Cut(query, "=")
	if !ok {
		return false
	}
	value = unquoteQuery(value)
	switch key {
	case "isSuspended":
		return (data["suspended"] == true) == (value == "true")
	case "isArchived":
		return (data["archived"] == true) == (value == "true")
	case "orgUnitPath":
		return str(data, "orgUnitPath") == value
	case "email":
		return strings.EqualFold(str(data, "primaryEmail"), value)
	default:
		return false
	}
}

var userQueryPattern = regexp.MustCompile(`^(email:|email=|isSuspended=|isArchived=|orgUnitPath=)('[^']*'|"[^"]*"|[^\s]+)$`)

func validateUserQuery(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if !userQueryPattern.MatchString(raw) || strings.Contains(raw, "*") {
		return unsupported("compound queries and this user search predicate are not implemented")
	}
	key, value, ok := strings.Cut(raw, "=")
	if ok && (key == "isSuspended" || key == "isArchived") {
		value = unquoteQuery(value)
		if value != "true" && value != "false" {
			return bad("invalid boolean user search value")
		}
	}
	return nil
}

func (d *Directory) photoRoute(r *http.Request, user *record) (any, int, error) {
	switch r.Method {
	case http.MethodGet:
		if user.photo == nil {
			return nil, 0, missing("photo not found")
		}
		photo := clone(user.photo)
		photo["primaryEmail"] = str(user.data, "primaryEmail")
		return photo, 200, nil
	case http.MethodPut, http.MethodPatch:
		body, err := decode(r)
		if err != nil {
			return nil, 0, err
		}
		if str(body, "photoData") == "" {
			return nil, 0, bad("photoData is required")
		}
		photo := object{
			"kind": "admin#directory#user#photo", "id": str(user.data, "id"),
			"primaryEmail": str(user.data, "primaryEmail"), "photoData": str(body, "photoData"),
			"etag": etag(str(user.data, "id"), d.idRevision()),
		}
		for _, key := range []string{"mimeType", "height", "width"} {
			if v, ok := body[key]; ok {
				photo[key] = v
			}
		}
		user.photo = photo
		user.data["thumbnailPhotoEtag"] = photo["etag"]
		return clone(photo), 200, nil
	case http.MethodDelete:
		if user.photo == nil {
			return nil, 0, missing("photo not found")
		}
		user.photo = nil
		delete(user.data, "thumbnailPhotoEtag")
		return nil, 204, nil
	}
	return nil, 0, missing("route not found")
}

// userMembership falls back to email and alias matches only within the user's
// customer; other customers' groups reference the user by ID.
func userMembership(group, user *record) *record {
	if group.customer == user.customer {
		return memberForOwner(group, user, "user")
	}
	return group.members[str(user.data, "id")]
}
