package directory

import (
	"net/http"
	"slices"
)

func (d *Directory) aliasesRoute(r *http.Request, kind string, owner *record, path []string) (any, int, error) {
	if kind == "user" && owner.data["isGuestUser"] == true {
		return nil, 0, bad("aliases are not supported for guest users")
	}
	if len(path) == 0 {
		switch r.Method {
		case http.MethodGet:
			items := make([]object, 0, len(owner.aliases))
			for _, alias := range owner.aliases {
				items = append(items, aliasObject(owner, alias))
			}
			return object{"kind": "admin#directory#aliases", "aliases": items}, 200, nil
		case http.MethodPost:
			body, err := decode(r)
			if err != nil {
				return nil, 0, err
			}
			address, domain, err := email(str(body, "alias"))
			if err != nil {
				return nil, 0, err
			}
			if domain != owner.domain {
				return nil, 0, bad("alias cannot move to another customer")
			}
			if err := d.reserve(address, ref{kind, str(owner.data, "id")}); err != nil {
				return nil, 0, err
			}
			owner.aliases = append(owner.aliases, address)
			slices.Sort(owner.aliases)
			owner.data["aliases"] = slices.Clone(owner.aliases)
			owner.data["etag"] = etag(str(owner.data, "id"), d.idRevision())
			if kind == "user" {
				d.recordActivityLocked("ADD_NICKNAME", "USER", owner.domain, str(owner.data, "id"), str(owner.data, "id"), "", "add", aliasObject(owner, address))
			}
			return aliasObject(owner, address), 200, nil
		}
	}
	if len(path) == 1 && r.Method == http.MethodDelete {
		address, _, err := email(path[0])
		if err != nil {
			return nil, 0, err
		}
		index := slices.Index(owner.aliases, address)
		if index < 0 {
			return nil, 0, missing("alias not found")
		}
		owner.aliases = slices.Delete(owner.aliases, index, index+1)
		owner.data["aliases"] = slices.Clone(owner.aliases)
		owner.data["etag"] = etag(str(owner.data, "id"), d.idRevision())
		delete(d.emails, address)
		if kind == "user" {
			d.recordActivityLocked("REMOVE_NICKNAME", "USER", owner.domain, str(owner.data, "id"), str(owner.data, "id"), "", "delete", aliasObject(owner, address))
		}
		return nil, 204, nil
	}
	return nil, 0, missing("route not found")
}

func aliasObject(owner *record, alias string) object {
	return object{
		"kind": "admin#directory#alias", "id": str(owner.data, "id"),
		"primaryEmail": primaryEmail(owner), "alias": alias,
		"etag": etag(str(owner.data, "id"), 1),
	}
}

func primaryEmail(owner *record) string {
	if v := str(owner.data, "primaryEmail"); v != "" {
		return v
	}
	return str(owner.data, "email")
}
