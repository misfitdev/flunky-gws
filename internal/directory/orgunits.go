package directory

import (
	"net/http"
	"slices"
	"strings"
)

func (d *Directory) orgUnitsRoute(r *http.Request, path []string) (any, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(path) < 2 || path[1] != "orgunits" {
		return nil, 0, missing("route not found")
	}
	customerID := path[0]
	if customerID == "my_customer" {
		customerID = customer(d.primary)
	}
	if !strings.HasPrefix(customerID, "C-") {
		return nil, 0, bad("invalid customer")
	}
	if d.configured != "" && customerID != customer(d.configured) {
		return nil, 0, bad("unknown customer")
	}
	if len(path) == 2 || len(path) == 3 && path[2] == "" {
		switch r.Method {
		case http.MethodPost:
			if d.orgUnits[customerID] == nil {
				d.orgUnits[customerID] = make(map[string]*record)
			}
			return d.insertOrgUnit(r, customerID)
		case http.MethodGet:
			return d.listOrgUnits(r, customerID)
		}
	}
	key := strings.Join(path[2:], "/")
	unitPath := cleanOrgPath(key)
	if !strings.HasPrefix(key, "/") {
		if byID := d.orgPathForID(customerID, key); byID != "" {
			unitPath = byID
		}
	}
	unit := d.orgUnits[customerID][unitPath]
	if unit == nil {
		if unitPath == "/" && r.Method == http.MethodGet {
			return rootOrgUnit(customerID, d.rootOrgUnitID(customerID)), http.StatusOK, nil
		}
		return nil, 0, missing("organizational unit not found")
	}
	switch r.Method {
	case http.MethodGet:
		return d.orgUnitView(customerID, unit.data), 200, nil
	case http.MethodPut, http.MethodPatch:
		if unitPath == "/" {
			return nil, 0, bad("the root organizational unit cannot be changed")
		}
		return d.changeOrgUnit(r, customerID, unitPath, unit)
	case http.MethodDelete:
		if unitPath == "/" {
			return nil, 0, bad("the root organizational unit cannot be deleted")
		}
		return d.deleteOrgUnit(customerID, unitPath)
	}
	return nil, 0, missing("route not found")
}

func cleanOrgPath(path string) string {
	path = "/" + strings.Trim(path, "/")
	if path == "/" {
		return "/"
	}
	return path
}

func (d *Directory) hasOrgUnit(domain, path string) bool {
	path = cleanOrgPath(path)
	return path == "/" || d.orgUnits[customer(domain)][path] != nil
}

func (d *Directory) insertOrgUnit(r *http.Request, customerID string) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	name := str(body, "name")
	if name == "" || strings.Contains(name, "/") {
		return nil, 0, bad("invalid organizational unit name")
	}
	if err := validateOrgFields(body); err != nil {
		return nil, 0, err
	}
	parent, err := d.resolveOrgParent(customerID, body, "/")
	if err != nil {
		return nil, 0, err
	}
	path := strings.TrimRight(parent, "/") + "/" + name
	if d.orgUnits[customerID][path] != nil {
		return nil, 0, conflict("organizational unit already exists")
	}
	id := d.id()
	data := object{
		"kind": "admin#directory#orgUnit", "orgUnitId": id, "orgUnitPath": path,
		"name": name, "parentOrgUnitPath": parent, "etag": etag(id, d.next),
	}
	for _, key := range []string{"description", "blockInheritance"} {
		if v := body[key]; v != nil {
			data[key] = v
		}
	}
	if parentUnit := d.orgUnits[customerID][parent]; parentUnit != nil {
		data["parentOrgUnitId"] = str(parentUnit.data, "orgUnitId")
	}
	unit := &record{data: data, customer: customerID}
	d.orgUnits[customerID][path] = unit
	return d.orgUnitView(customerID, data), 200, nil
}

// orgUnitView derives the synthetic root's ID for top-level units so SQLite
// never stores a parent relation to a record that may not exist.
func (d *Directory) orgUnitView(customerID string, data object) object {
	return orgUnitViewWithRoot(data, func() string { return d.rootOrgUnitID(customerID) })
}

// orgUnitViewWithRoot derives a top-level unit's parent ID from the root. A
// stored root may itself carry parentOrgUnitPath "/", so it is excluded.
func orgUnitViewWithRoot(data object, rootID func() string) object {
	view := clone(data)
	if str(view, "orgUnitPath") != "/" && str(view, "parentOrgUnitPath") == "/" && str(view, "parentOrgUnitId") == "" {
		view["parentOrgUnitId"] = rootID()
	}
	return view
}

func (d *Directory) listOrgUnits(r *http.Request, customerID string) (any, int, error) {
	// rootOrgUnitID scans every unit, so resolve it at most once per list.
	var root string
	rootID := func() string {
		if root == "" {
			root = d.rootOrgUnitID(customerID)
		}
		return root
	}
	q := r.URL.Query()
	key := q.Get("orgUnitPath")
	parent := cleanOrgPath(key)
	if !strings.HasPrefix(key, "/") {
		if byID := d.orgPathForID(customerID, key); byID != "" {
			parent = byID
		}
	}
	if parent != "/" && d.orgUnits[customerID][parent] == nil {
		return nil, 0, missing("organizational unit not found")
	}
	mode := q.Get("type")
	if mode == "" {
		mode = "children"
	}
	if !slices.Contains([]string{"children", "all", "allIncludingParent"}, mode) {
		return nil, 0, bad("invalid type")
	}
	items := make([]object, 0)
	if mode == "allIncludingParent" && parent == "/" && d.orgUnits[customerID][parent] == nil {
		items = append(items, rootOrgUnit(customerID, d.rootOrgUnitID(customerID)))
	}
	for path, unit := range d.orgUnits[customerID] {
		if path == parent {
			if mode == "allIncludingParent" {
				items = append(items, orgUnitViewWithRoot(unit.data, rootID))
			}
			continue
		}
		if mode == "children" {
			if str(unit.data, "parentOrgUnitPath") == parent {
				items = append(items, orgUnitViewWithRoot(unit.data, rootID))
			}
		} else if strings.HasPrefix(path, strings.TrimRight(parent, "/")+"/") {
			items = append(items, orgUnitViewWithRoot(unit.data, rootID))
		}
	}
	sortItems(items, "orgUnitPath", false)
	return object{"kind": "admin#directory#orgUnits", "organizationUnits": items}, 200, nil
}

func (d *Directory) changeOrgUnit(r *http.Request, customerID, path string, unit *record) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	name := str(unit.data, "name")
	if raw, ok := body["name"]; ok {
		var valid bool
		name, valid = raw.(string)
		if !valid || name == "" || strings.Contains(name, "/") {
			return nil, 0, bad("invalid organizational unit name")
		}
	}
	if err := validateOrgFields(body); err != nil {
		return nil, 0, err
	}
	parent, err := d.resolveOrgParent(customerID, body, str(unit.data, "parentOrgUnitPath"))
	if err != nil {
		return nil, 0, err
	}
	if parent == path || strings.HasPrefix(parent, path+"/") {
		return nil, 0, bad("organizational unit cycle")
	}
	newPath := strings.TrimRight(parent, "/") + "/" + name
	if newPath != path && d.orgUnits[customerID][newPath] != nil {
		return nil, 0, conflict("organizational unit already exists")
	}
	for _, key := range []string{"description", "blockInheritance"} {
		if value, ok := body[key]; ok {
			if value == nil {
				delete(unit.data, key)
			} else {
				unit.data[key] = value
			}
		}
	}
	unit.data["name"] = name
	unit.data["parentOrgUnitPath"] = parent
	unit.data["orgUnitPath"] = newPath
	if parentUnit := d.orgUnits[customerID][parent]; parentUnit != nil {
		unit.data["parentOrgUnitId"] = str(parentUnit.data, "orgUnitId")
	} else {
		delete(unit.data, "parentOrgUnitId")
	}
	unit.data["etag"] = etag(str(unit.data, "orgUnitId"), d.idRevision())
	if newPath != path {
		descendants := make([]string, 0)
		for old := range d.orgUnits[customerID] {
			if strings.HasPrefix(old, path+"/") {
				descendants = append(descendants, old)
			}
		}
		slices.SortFunc(descendants, func(a, b string) int { return len(a) - len(b) })
		delete(d.orgUnits[customerID], path)
		d.orgUnits[customerID][newPath] = unit
		for _, old := range descendants {
			child := d.orgUnits[customerID][old]
			next := newPath + strings.TrimPrefix(old, path)
			delete(d.orgUnits[customerID], old)
			d.orgUnits[customerID][next] = child
			child.data["orgUnitPath"] = next
			oldParent := str(child.data, "parentOrgUnitPath")
			child.data["parentOrgUnitPath"] = newPath + strings.TrimPrefix(oldParent, path)
			child.data["etag"] = etag(str(child.data, "orgUnitId"), d.idRevision())
		}
		for _, user := range d.users {
			if user.customer == customerID {
				old := cleanOrgPath(str(user.data, "orgUnitPath"))
				if old == path || strings.HasPrefix(old, path+"/") {
					user.data["orgUnitPath"] = newPath + strings.TrimPrefix(old, path)
					user.data["etag"] = etag(str(user.data, "id"), d.idRevision())
				}
			}
		}
	}
	return d.orgUnitView(customerID, unit.data), 200, nil
}

func (d *Directory) deleteOrgUnit(customerID, path string) (any, int, error) {
	for other := range d.orgUnits[customerID] {
		if strings.HasPrefix(other, path+"/") {
			return nil, 0, bad("organizational unit has children")
		}
	}
	for _, user := range d.users {
		if user.customer == customerID && cleanOrgPath(str(user.data, "orgUnitPath")) == path && !user.deleted {
			return nil, 0, bad("organizational unit contains users")
		}
	}
	units := d.orgUnits[customerID]
	var rootID string
	if units["/"] == nil && strings.HasPrefix(str(units[path].data, "orgUnitId"), "id:root:"+customerID) {
		rootID = d.rootOrgUnitID(customerID)
	}
	delete(units, path)
	if rootID != "" && d.rootOrgUnitID(customerID) != rootID {
		// Persist the previously visible root identity with the deletion.
		units["/"] = &record{data: rootOrgUnit(customerID, rootID), customer: customerID}
	}
	return nil, 204, nil
}

func (d *Directory) orgPathForID(customerID, id string) string {
	for path, unit := range d.orgUnits[customerID] {
		if str(unit.data, "orgUnitId") == id {
			return path
		}
	}
	if id != "" && id == d.rootOrgUnitID(customerID) {
		return "/"
	}
	return ""
}

// The top-level OU is usually derived without changing the state.
func rootOrgUnit(customerID, id string) object {
	return object{"kind": "admin#directory#orgUnit", "orgUnitId": id, "orgUnitPath": "/",
		"name": strings.TrimPrefix(customerID, "C-"), "etag": etag(id, 0)}
}

func (d *Directory) rootOrgUnitID(customerID string) string {
	if root := d.orgUnits[customerID]["/"]; root != nil {
		return str(root.data, "orgUnitId")
	}
	id := "id:root:" + customerID
	// Legacy fixtures may contain opaque IDs. Give a stored unit precedence
	// over a synthetic ID and reserve the next available ID for this root.
	used := make(map[string]bool)
	for _, unit := range d.orgUnits[customerID] {
		value := str(unit.data, "orgUnitId")
		if strings.HasPrefix(value, id) {
			used[value] = true
		}
	}
	for used[id] {
		id += ":root"
	}
	return id
}

func (d *Directory) resolveOrgParent(customerID string, body object, parent string) (string, error) {
	rawPath, pathSet := body["parentOrgUnitPath"]
	if pathSet {
		path, ok := rawPath.(string)
		if !ok {
			return "", bad("invalid parentOrgUnitPath")
		}
		parent = cleanOrgPath(path)
	}
	if rawID, ok := body["parentOrgUnitId"]; ok {
		id, valid := rawID.(string)
		if !valid || id == "" {
			return "", bad("invalid parentOrgUnitId")
		}
		path := d.orgPathForID(customerID, id)
		if path == "" || pathSet && parent != path {
			return "", bad("parentOrgUnitId does not identify the selected parent")
		}
		parent = path
	}
	if parent != "/" && d.orgUnits[customerID][parent] == nil {
		return "", bad("parent organizational unit not found")
	}
	return parent, nil
}

func validateOrgFields(body object) error {
	if description := body["description"]; description != nil {
		if _, ok := description.(string); !ok {
			return bad("invalid description")
		}
	}
	if blockInheritance := body["blockInheritance"]; blockInheritance != nil {
		if _, ok := blockInheritance.(bool); !ok {
			return bad("invalid blockInheritance")
		}
	}
	return nil
}
