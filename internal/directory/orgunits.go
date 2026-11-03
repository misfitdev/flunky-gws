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
	unitPath := cleanOrgPath(strings.Join(path[2:], "/"))
	unit := d.orgUnits[customerID][unitPath]
	if unit == nil {
		return nil, 0, missing("organizational unit not found")
	}
	switch r.Method {
	case http.MethodGet:
		return clone(unit.data), 200, nil
	case http.MethodPut, http.MethodPatch:
		return d.changeOrgUnit(r, customerID, unitPath, unit)
	case http.MethodDelete:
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
	parent := cleanOrgPath(str(body, "parentOrgUnitPath"))
	if parent != "/" && d.orgUnits[customerID][parent] == nil {
		return nil, 0, bad("parent organizational unit not found")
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
		if v, ok := body[key]; ok {
			data[key] = v
		}
	}
	if parentUnit := d.orgUnits[customerID][parent]; parentUnit != nil {
		data["parentOrgUnitId"] = str(parentUnit.data, "orgUnitId")
	}
	unit := &record{data: data, customer: customerID}
	d.orgUnits[customerID][path] = unit
	return clone(data), 200, nil
}

func (d *Directory) listOrgUnits(r *http.Request, customerID string) (any, int, error) {
	q := r.URL.Query()
	parent := cleanOrgPath(q.Get("orgUnitPath"))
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
	for path, unit := range d.orgUnits[customerID] {
		if path == parent {
			if mode == "allIncludingParent" {
				items = append(items, clone(unit.data))
			}
			continue
		}
		if mode == "children" {
			if str(unit.data, "parentOrgUnitPath") == parent {
				items = append(items, clone(unit.data))
			}
		} else if strings.HasPrefix(path, strings.TrimRight(parent, "/")+"/") {
			items = append(items, clone(unit.data))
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
	parent := str(unit.data, "parentOrgUnitPath")
	if raw, ok := body["parentOrgUnitPath"]; ok {
		value, valid := raw.(string)
		if !valid {
			return nil, 0, bad("invalid parentOrgUnitPath")
		}
		parent = cleanOrgPath(value)
		if parent != "/" && d.orgUnits[customerID][parent] == nil {
			return nil, 0, bad("parent organizational unit not found")
		}
		if parent == path || strings.HasPrefix(parent, path+"/") {
			return nil, 0, bad("organizational unit cycle")
		}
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
		}
		for _, user := range d.users {
			if user.customer == customerID {
				old := str(user.data, "orgUnitPath")
				if old == path || strings.HasPrefix(old, path+"/") {
					user.data["orgUnitPath"] = newPath + strings.TrimPrefix(old, path)
				}
			}
		}
	}
	return clone(unit.data), 200, nil
}

func (d *Directory) deleteOrgUnit(customerID, path string) (any, int, error) {
	for other := range d.orgUnits[customerID] {
		if strings.HasPrefix(other, path+"/") {
			return nil, 0, bad("organizational unit has children")
		}
	}
	for _, user := range d.users {
		if user.customer == customerID && str(user.data, "orgUnitPath") == path && !user.deleted {
			return nil, 0, bad("organizational unit contains users")
		}
	}
	delete(d.orgUnits[customerID], path)
	return nil, 204, nil
}
