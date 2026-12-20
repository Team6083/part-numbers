package config

import (
	"fmt"
	"strings"
)

// ClientRole is a role defined on a Keycloak client (written client:role).
type ClientRole struct {
	Client string
	Role   string
}

// RoleList is a parsed ADMIN_ROLES / ALLOWED_ROLES value: realm roles are bare
// names, client roles are written "client-id:role".
type RoleList struct {
	Realm  []string
	Client []ClientRole
}

// Empty reports whether the list has no entries.
func (r RoleList) Empty() bool { return len(r.Realm) == 0 && len(r.Client) == 0 }

func (r RoleList) String() string {
	parts := append([]string(nil), r.Realm...)
	for _, c := range r.Client {
		parts = append(parts, c.Client+":"+c.Role)
	}
	return strings.Join(parts, ",")
}

// ParseRoleList parses a comma-separated role list. Whitespace around entries
// is trimmed and empty entries are ignored. An entry with a colon is a client
// role (split at the first colon); otherwise it is a realm role.
func ParseRoleList(s string) (RoleList, error) {
	var out RoleList
	for _, e := range splitList(s) {
		client, role, isClient := strings.Cut(e, ":")
		if !isClient {
			out.Realm = append(out.Realm, e)
			continue
		}
		if client == "" || role == "" {
			return RoleList{}, fmt.Errorf("invalid role %q (expected client:role)", e)
		}
		out.Client = append(out.Client, ClientRole{Client: client, Role: role})
	}
	return out, nil
}
