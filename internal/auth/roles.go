package auth

// Cap is something a person may do on a site.
type Cap string

// Capabilities.
const (
	CapRead       Cap = "read"        // open the admin, list and read entries
	CapEditOwn    Cap = "edit_own"    // create entries, edit own drafts
	CapEditAny    Cap = "edit_any"    // edit anyone's entries
	CapPublishOwn Cap = "publish_own" // publish own entries
	CapPublish    Cap = "publish"     // publish, schedule or unpublish any entry
	CapUpload     Cap = "upload"      // add and edit media
	CapStructure  Cap = "structure"   // terms, menus, redirects
	CapModerate   Cap = "moderate"    // comment queue
	CapReview     Cap = "review"      // accept or reject suggestions
	CapNote       Cap = "note"        // internal notes, suggestions
	CapSettings   Cap = "settings"    // site settings, appearance, import
	CapMembers    Cap = "members"     // people and invitations
)

// Roles granted per site, most powerful first. Owners (users.is_owner) can
// do everything on every site.
var Roles = []string{"admin", "editor", "author", "contributor", "reviewer", "moderator"}

// RoleLabels are display names.
var RoleLabels = map[string]string{
	"owner": "Owner", "admin": "Site admin", "editor": "Editor", "author": "Author",
	"contributor": "Contributor", "reviewer": "Reviewer", "moderator": "Comment moderator",
}

// RoleHelp describes each role, for the people screen.
var RoleHelp = map[string]string{
	"admin":       "One site's settings, theme, members and all content",
	"editor":      "All content, media, structure, publishing, suggestions and comments",
	"author":      "Write, publish and edit their own entries; upload media",
	"contributor": "Write their own drafts and submit them for review",
	"reviewer":    "Read, add internal notes, accept or reject suggestions",
	"moderator":   "Comment queue only",
}

var roleCaps = map[string][]Cap{
	"admin":       {CapRead, CapEditOwn, CapEditAny, CapPublishOwn, CapPublish, CapUpload, CapStructure, CapModerate, CapReview, CapNote, CapSettings, CapMembers},
	"editor":      {CapRead, CapEditOwn, CapEditAny, CapPublishOwn, CapPublish, CapUpload, CapStructure, CapModerate, CapReview, CapNote},
	"author":      {CapRead, CapEditOwn, CapPublishOwn, CapUpload, CapNote},
	"contributor": {CapRead, CapEditOwn, CapNote},
	"reviewer":    {CapRead, CapReview, CapNote},
	"moderator":   {CapModerate},
}

// ValidRole reports whether r is a grantable role.
func ValidRole(r string) bool {
	_, ok := roleCaps[r]
	return ok
}

// RoleCan reports whether a role has a capability. "owner" has all.
func RoleCan(role string, c Cap) bool {
	if role == "owner" {
		return true
	}
	for _, x := range roleCaps[role] {
		if x == c {
			return true
		}
	}
	return false
}

// RoleNeeds2FA reports whether a role must use TOTP.
func RoleNeeds2FA(role string) bool {
	return role == "owner" || role == "admin" || role == "editor"
}

// RoleRank orders roles for "at least" comparisons and sorting.
func RoleRank(role string) int {
	switch role {
	case "owner":
		return 100
	case "admin":
		return 90
	case "editor":
		return 80
	case "author":
		return 60
	case "contributor":
		return 50
	case "reviewer":
		return 40
	case "moderator":
		return 30
	}
	return 0
}
