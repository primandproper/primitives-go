package static

import (
	"slices"
	"testing"

	"github.com/primandproper/primitives-go/v3/authorization"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// policies generates a policy ValidateRoles accepts. A role inherits only from
// roles declared before it, which is what keeps the policy free of cycles.
//
// The names include one holding a NUL, which the resolver answers for without
// memoizing.
func policies() *rapid.Generator[[]authorization.Role] {
	return rapid.Custom(func(t *rapid.T) []authorization.Role {
		names := rapid.SliceOfNDistinct(
			rapid.SampledFrom([]string{"a", "b", "ab", "a\x00b", "admin", "member"}), 0, 6, rapid.ID[string],
		).Draw(t, "names")

		roles := make([]authorization.Role, 0, len(names))
		for i, name := range names {
			role := authorization.Role{
				Name: name,
				Permissions: rapid.SliceOfN(
					rapid.SampledFrom([]authorization.Permission{permRead, permWrite, permDelete, "a", "b"}), 0, 2,
				).Draw(t, "permissions"),
			}

			if i > 0 {
				role.Inherits = rapid.SliceOfN(rapid.SampledFrom(names[:i]), 0, 2).Draw(t, "inherits")
			}

			roles = append(roles, role)
		}

		return roles
	})
}

// granted works out what roles grant by walking the policy, without the
// expansion or the memo the resolver uses.
func granted(policy []authorization.Role, names []string) []authorization.Permission {
	var out []authorization.Permission

	for i := range policy {
		if slices.Contains(names, policy[i].Name) {
			out = append(out, policy[i].Permissions...)
			out = append(out, granted(policy, policy[i].Inherits)...)
		}
	}

	return out
}

func TestProperty_Resolver_IgnoresRoleOrderAndRepetition(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		policy := policies().Draw(t, "policy")

		// "ghost" is in no policy.
		names := rapid.SliceOfN(
			rapid.SampledFrom([]string{"a", "b", "ab", "a\x00b", "admin", "member", "ghost"}), 1, 6,
		).Draw(t, "roles")
		repeated := rapid.SliceOfN(rapid.SampledFrom(names), 0, 4).Draw(t, "repeated")
		rearranged := rapid.Permutation(slices.Concat(names, repeated)).Draw(t, "rearranged")

		resolver, err := NewResolver(policy)
		must.NoError(t, err)

		want := authorization.NewPermissionSet(granted(policy, names)...).Slice()

		// The same resolver answers both, so the second may come from the memo.
		for _, roles := range [][]string{names, rearranged} {
			got, resolveErr := resolver.PermissionsForRoles(T.Context(), roles...)
			must.NoError(t, resolveErr)
			test.Eq(t, want, got.Slice(), test.Sprintf("roles %q", roles))
		}
	})
}
