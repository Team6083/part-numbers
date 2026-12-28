# Acceptance mapping

Maps each acceptance item to the automated tests that cover it.
Tests live in `internal/api` (API integration tests; every request and response is also
validated against `api/openapi.yaml`), `internal/authz`, `internal/numbering`,
`internal/scheme`, `internal/config`, `internal/partbook` and `cmd/part-numbers`. Partbook is
a fake HTTP server (`internal/testutil/partbook.go`) that can answer normally, 404, 500 or slowly.

Run: `go test -race -count=1 ./...` (needs Docker; MongoDB is started with testcontainers).

## Numbering

| Acceptance item | Tests (file) |
| --- | --- |
| A new project has only 0000; the first assembly is 01 and its first part 0101 | `TestItemNumbering` (`internal/api/items_test.go`), `TestCreateProject` (`projects_test.go`) |
| With 0400 under 0200, a part under 0400 is 0401 | `TestItemPartNumberUnderOtherAssemblyKeepsXX` (`items_test.go`) |
| A part created directly under 0000 is 0001, with an empty `folderPath` | `TestItemPartNumberUnderOtherAssemblyKeepsXX`, `TestItemFolderPathsExampleTree` (`items_tree_test.go`) |
| Obsolete numbers are never allocated again | `TestItemNumbering`, `TestItemObsoleteRestore` (`items_tree_test.go`) |
| Running out of 01–99 returns 409 `numbers_exhausted` (assemblies and parts) | `TestItemCreateExhaustion`, `TestItemCreatePartExhaustion` (`items_test.go`); pure function: `TestXXYYExhaustion` (`internal/scheme/xxyy_test.go`) |
| Creating an assembly without `parentId` returns 400 | `TestItemCreateValidation` (`items_test.go`) |
| 50 concurrent part creations all succeed with distinct numbers | `TestItemCreateConcurrent` (`items_test.go`) |
| `6083-23-P-0401` splits correctly; the default prefix of two 16-character keys (33 characters) can be created | `TestSplitPartNumber` (`internal/numbering/numbering_test.go`), `TestMaximumLengthKeysFormValidPrefix` (`projects_test.go`), `TestLongKeyProjectEndToEnd` (`partnumbers_test.go`) |

## Multibody parts, materials and revisions

| Acceptance item | Tests (file) |
| --- | --- |
| Under 0400, creating a part, a multibody part and a part gives `P-0401`, `M-0402`, `P-0403`; a multibody part directly under 0000 is `M-0001` | `TestMultibodyNumbering` (`internal/api/multibody_test.go`); pure function: `TestXXYYMultibodyAllocation` (`internal/scheme/xxyy_test.go`) |
| A multibody part found by its full number; a wrong type letter returns 404; `M` is accepted in any case | `TestMultibodyNumbering`, `TestXXYYParse` (`xxyy_test.go`) |
| Multibody parts cannot change parent in `xxyy`, share the folder of their parent, and keep an assembly from being obsoleted while active | `TestMultibodyNumbering`, `TestXXYYReparentAndPublicData` (`xxyy_test.go`) |
| The test-only serial scheme still runs the whole flow, including multibody parts | `TestSerialSchemeEndToEnd` (`internal/api/partnumbers_test.go`), `TestMultibodyWithSerialScheme` (`multibody_test.go`), `TestSerialThroughInterface` (`xxyy_test.go`) |
| `sourceId` pointing at a multibody part under another assembly, at a part, or set on an assembly or multibody part returns 400; an obsolete source is accepted; `null` clears | `TestItemSourceRules` (`multibody_test.go`) |
| `materialId` pointing at a retired material returns 400; after retiring a material, items that already have it are unaffected | `TestItemMaterialRules` (`multibody_test.go`) |
| `revision` on an assembly or multibody part, or outside 1–99, returns 400 | `TestItemRevisionRules` (`multibody_test.go`) |
| The new fields need `numbering:edit` and are not tree changes; the item list carries them with the material resolved | `TestItemRefsPermissionsAndVersions` (`multibody_test.go`) |
| Adding a material writes the audit record `material_create`, a change writes `material_update` with the changed fields, and a change that changes nothing writes none | `TestMaterialAudit` (`internal/api/materials_test.go`) |
| A move that would separate a part from its source, moving either one, returns 409 `invalid_parent` with `details.items`; a part without a source, and a move that also clears or replaces `sourceId`, are not affected | `TestReparentKeepsSourcePairs`, `TestReparentRacesSourceChange` (`multibody_test.go`) |
| A caller who is not a server admin gets 403 when adding or changing a material; a name that differs only in case returns 409 `material_exists`; `If-Match` is required and checked | `TestMaterialLifecycle` (`internal/api/materials_test.go`) |

## Updates and folder paths

| Acceptance item | Tests (file) |
| --- | --- |
| Every `folderPath` of the example tree is correct | `TestItemFolderPathsExampleTree` (`items_tree_test.go`), `TestFolderPaths` (`internal/numbering/tree_test.go`) |
| Moving 0400 under 0300 updates the paths of 0400 and 0401; moving 0200 under 0400 returns 409 `invalid_parent` | `TestItemReparent` (`items_tree_test.go`), `TestFolderPathAfterReparent`, `TestWouldCycle` (`tree_test.go`) |
| Concurrent reparents (A under B, B under A): only one succeeds | `TestItemConcurrentReparent` (`items_tree_test.go`) |
| Obsoleting an assembly with active children returns 409 `has_active_children`; restoring a child of an obsolete parent returns 409 `parent_obsolete` | `TestItemObsoleteRestore` (`items_tree_test.go`) |
| Obsoleting or moving 0000 returns 409 `top_assembly_immutable`; renaming the project leaves 0000's name unchanged | `TestItemReparent`, `TestItemObsoleteRestore`, `TestUpdateProject` (`projects_test.go`) |
| Moving an obsolete assembly returns 400 | `TestItemReparent` (`items_tree_test.go`) |
| Moving an assembly that would leave a BOM line whose item is no longer below its assembly returns 409 `bom_conflict` and lists the lines in `details.lines` | `TestBOMReparentConflict` (`internal/api/bom_test.go`); pure function: `TestBrokenByMove` (`internal/bom/bom_test.go`) |

## Prefix changes

| Acceptance item | Tests (file) |
| --- | --- |
| Anyone but a server admin (project admins included) gets 403 | `TestPrefixChangeRequiresServerAdmin` (`internal/api/prefix_test.go`) |
| A missing or mismatched `confirmPrefix` returns 400 with an error on `details.fields.confirmPrefix` | `TestPrefixChangeConfirmAndValidation` (`prefix_test.go`) |
| Taking another project's current prefix or alias returns 409 `prefix_taken`; going back to the project's own alias succeeds | `TestPrefixTakenAndAliasReuse`, `TestConcurrentPrefixClaimsHaveOneWinner` (`prefix_test.go`) |
| After a change, `partNumber` uses the new prefix; the old number finds the same item with `matchedAlias` true | `TestPartNumberAfterPrefixChange` (`partnumbers_test.go`) |
| Creating a project with `prefix` returns 400 | `TestCreateProject` (`projects_test.go`) |

## Organization prefix and archiving

Tests are in `internal/api/orgs_archive_test.go`.

| Acceptance item | Tests |
| --- | --- |
| Project key `26a` gives the prefix `6083-26A` and the first part `6083-26A-P-0001`; looking up `6083-26a-P-0001` finds it | `TestProjectKeyIsUppercasedInDefaultPrefix` |
| The org prefix is set apart from the key, defaults to the key in uppercase and is validated; orgs stored without one use the default | `TestOrgPrefixCreateAndValidation`, `TestOrgWithoutStoredPrefix`; pure function: `TestOrgPrefix` (`internal/numbering/numbering_test.go`) |
| Changing the org prefix affects only projects created later and is audited (`org_prefix_change`); a default prefix that is already used returns 409 `prefix_taken` | `TestOrgPrefixChange`, `TestOrgsSharingAPrefixCannotShareAProjectKey` |
| Only a server admin archives and unarchives, with `If-Match`; repeating a call changes nothing; both are audited | `TestOrgArchiveLifecycle` |
| Every write in an archived org except revoking a share link returns 409 `org_archived`, for server admins too, while reads and lookups work; unarchiving restores writing | `TestArchivedOrgRefusesWritesAndAllowsReads` |

## Permissions

| Acceptance item | Tests (file) |
| --- | --- |
| A viewer binding on `/6083` covers `/6083/mech` but not `/60831` | `TestGroupBindingMatching` (`internal/authz/authz_test.go`), `TestBindingsGrantAccess` (`internal/api/bindings_test.go`) |
| An org editor is editor on every project of the org; a project-level viewer binding does not downgrade it | `TestOrgBindingNotDowngradedByProject` (`authz_test.go`) |
| The scopes of all matching org, project and group bindings add up; an unknown stored role grants nothing | `TestRolesAreCombined` (`roles_test.go`), `TestRolesAddUp` (`authz_test.go`) |
| A reviewer releases a BOM but cannot edit the BOM or items (403) | `TestReviewerReleasesButDoesNotEdit` (`roles_test.go`) |
| A binding needs a non-empty list of known roles without repeats (400 on `roles`); the same set in another order changes nothing; a change is audited with the old and new lists | `TestBindingRoleLists` (`roles_test.go`) |
| Bindings stored with a single role are converted at start-up, keeping what they grant; repeating it changes nothing | `TestMigrateBindingRoles` (`internal/store/migrate_test.go`) |
| `GET /roles` lists the four roles with the scopes that are enforced | `TestRolesMatchEnforcement` (`roles_test.go`) |
| `core:manage_members` on any org, also one without projects, allows managing its bindings and searching users; in an archived org `myScopes` lists only view scopes while such reads keep working | `TestOrgAdminOfAnEmptyOrg` (`roles_test.go`), `TestCanManageMembersAnywhere` (`authz_test.go`) |
| `GET /me` lists the roles from all bindings and the token's name claims; outside `ALLOWED_ROLES` it answers 200 with `allowed` false and no roles | `TestMe` (`orgs_test.go`), `TestMeProfile`, `TestRolesAreCombined` (`roles_test.go`) |
| `private` is 404 to non-members; `internal` is readable but not writable by every signed-in user | `TestVisibility` (`authz_test.go`), `TestProjectVisibilityAndRoles` (`projects_test.go`), `TestItemPermissions` (`partnumbers_test.go`) |
| An editor obsoleting gets 403 `forbidden`; a user outside `ALLOWED_ROLES` gets 403 `missing_role` | `TestItemPermissions` (`partnumbers_test.go`), `TestProjectVisibilityAndRoles` (`projects_test.go`) |
| With `PUBLIC_PROJECTS_ENABLED=false`, anonymous reads of `public` return 401 and setting `public` returns 400; when enabled, anonymous reads work and omit `createdBy` | `TestPublicProjectsFlagOff`, `TestPublicProjectsFlagOn` (`projects_test.go`), `TestItemPublicAnonymousRead` (`partnumbers_test.go`) |

## User names

| Acceptance item | Tests (file) |
| --- | --- |
| The name claims of the token are stored as the user's `profile`; a claim that is gone is removed, and a change of only one claim is stored despite the cache; claims that are not strings or are longer than 200 characters are dropped without failing the request; the name is the `name` claim, else `preferred_username`, else the `sub` | `TestNameProfileFromToken` (`internal/auth/profile_test.go`) |
| Actors carry the current `profile` next to the name stored with the record, user bindings carry `subjectProfile`; both are omitted when unknown, and anonymous reads and shared releases contain neither actors nor profiles | `TestActorProfiles` (`internal/api/profiles_test.go`) |
| A failed read of `users` does not fail a binding write; the stored name is returned and the write is audited | `TestBindingWritesSurviveProfileReadFailure` (`profiles_test.go`) |
| A list response reads `users` once | `TestListsReadUsersOnce` (`profiles_test.go`) |
| `GET /users` finds a person by email, name, nickname, given name, family name, or family name directly followed by given name; a start repairs search names that are missing or that an older version left outdated | `TestSearchUsersByAnyName` (`profiles_test.go`), `TestRepairSearchNames`, `TestRepairSearchNamesAfterRollback` (`internal/auth/profile_test.go`) |

## BOM

| Acceptance item | Tests (file) |
| --- | --- |
| With 0400 under 0200 and 0401 under 0400, 0000 and 0200 can both use 0401; 0300 using 0401 returns 409 `outside_subtree`, and so does 0400 using 0200 | `TestBOMSubtreeAndChildRules` (`internal/api/bom_test.go`); pure function: `TestIsStrictDescendant` (`internal/bom/bom_test.go`) |
| Using a multibody part, an obsolete item, or an item of another project returns 400 with a field error on `childId`; the assembly must be an active assembly of the project (400 on `parentItemId`) | `TestBOMSubtreeAndChildRules` |
| A second line for the same assembly and child returns 409 `line_exists` | `TestBOMSubtreeAndChildRules` |
| `quantity` must be 1–9999, `note` at most 500 characters, unknown fields and `childKind` values return 400 | `TestBOMLineValidation` |
| A line can change `quantity` and `note` only, with `If-Match`; deleting returns 204; a change that changes nothing is not written | `TestBOMLineLifecycleAndViews` |
| Lines carry display data of the assembly and the child (item or custom part) and their own `problems` | `TestBOMLineLifecycleAndViews`, `TestBOMObsoleteReference`, `TestBOMOutsideSubtreeProblem` |
| 0200 uses 0401; moving 0400 from 0200 to 0300 returns 409 `bom_conflict` with the line in `details`; after deleting the line the move succeeds | `TestBOMReparentConflict` |
| Obsoleting a used item is not blocked; the line stays and the draft reports `obsolete_reference` for it, until the item is restored | `TestBOMObsoleteReference` |
| The draft overview reports `missing_revision` for parts with a total above 0 and no revision | `TestBOMReleaseBlocked` (`internal/api/bomreleases_test.go`) |
| A line whose item is no longer below its assembly is reported as `outside_subtree`; a draft without lines is reported as `empty_bom` | `TestBOMOutsideSubtreeProblem`, `TestBOMDraftVersion`; pure function: `TestDraftProblems` (`internal/bom/bom_test.go`) |
| A new project has draft version 0 with `empty_bom`; every line and custom part write adds one to the version and `ETag`, rejected writes and no-op changes do not | `TestBOMDraftVersion`, `TestBOMLineLifecycleAndViews`, `TestBOMCustomParts` |
| Concurrent writers to one draft, on one or on several replicas, never lose a version increment | `TestBOMConcurrentDraftWrites` |
| A line created while its item is being moved out from under its assembly never leaves an illegal line | `TestBOMLineCreationRacesReparent` |
| Custom parts: field limits and URL check; `?linked=false` and `?linked=true` filter; `""` clears optional text; a linked custom part cannot be changed or used by a new line (409 `custom_part_linked`) | `TestBOMCustomParts` |
| A viewer reads the BOM but cannot write (403); an editor writes; a `private` project's BOM is 404 to non-members; a `public` project's BOM is readable anonymously (when enabled) and omits `createdBy` | `TestBOMPermissions`, `TestBOMPublicDisabled` |
| `myScopes` lists the numbering, then the BOM, then the core scopes, for viewer, editor, admin, server admin and anonymous callers | `TestMyScopesIncludeBOM` (`bom_test.go`), `TestServerAdminAndScopes` (`internal/authz/authz_test.go`) |
| The swerve example: with 0000 using 0100 x1, 0100 using 0700 x4 and bearing B x2, and 0700 using bearing B x3, bearing B has total 14 | `TestTotalsSwerveExample` (`internal/bom/totals_test.go`) |
| Three levels (0000 uses 0200 x2, 0200 uses 0400 x3, 0400 uses 0401 x2): 0401 has total 12 | `TestTotalsThreeLevels` (`totals_test.go`), `TestBOMTotals` (`internal/api/bomtotals_test.go`) |
| An assembly no line connects to a top-level assembly, and everything below it, has total 0 and no spares; lines of obsolete items still count | `TestTotalsDisconnectedSubtreeIsZero`, `TestTotalsIgnoreIllegalLinesAndCountObsolete` (`totals_test.go`), `TestBOMTotals` |
| An override's spares beat the rules; without one the rule of the effective material applies; overriding the material switches to the new material's rule | `TestSpareRules` (`totals_test.go`), `TestBOMTotals`, `TestBOMOverrides` (`bomtotals_test.go`) |
| A partbook category with a rule gives it to a subcategory without one; a subcategory with its own rule uses that | `TestSpareRulePartbookCategoryNearestWins` (`totals_test.go`); `TestBOMPartbookCategoryRules` (`bompartbook_test.go`) |
| Ratio 0.5, add 0, min 1: totals 1, 3 and 10 give spares 1, 2 and 5; the formula is integer math and totals cannot overflow | `TestSpareFormula`, `TestTotalsSaturate`, `TestRatio` (`totals_test.go`) |
| A draft of 500 lines answers `/totals` within 200 ms (the pure calculation is benchmarked; the timing assertion is skipped under `-race`) | `TestBOMTotalsPerformance500Lines` (`bomtotals_test.go`), `BenchmarkCalculate500Lines` (`totals_test.go`) |
| `/totals` lists the top-level assemblies and every used item with their effective material and revision, and the used partbook and custom parts, with `spareSource` | `TestBOMTotals` |
| Overrides: `If-None-Match: *` creates (a second create is 412), `If-Match` replaces (stale or missing is 412), neither is 428; both fields `null` on replace deletes (204) and on create is 400; targets and `materialId` are validated (an assembly or multibody part is 400 on `targetId`, a custom part linked to partbook is 409 `custom_part_linked`); a retired current material is still accepted on replace; DELETE needs `If-Match` | `TestBOMOverrides`, `TestBOMLinkCustomPart` (`bompartbook_test.go`); pure function: `TestPutPrecondition` (`internal/httpx/httpx_test.go`) |
| Spare rules: `ratio` is read exactly (0 to 10, at most two decimals, never rounded; three decimals return 400); `add` and `min` 0 to 9999; a second rule for a target returns 409 `rule_exists`; PATCH changes `ratio`, `add` and `min` only; DELETE returns 204 | `TestBOMSpareRules` |
| A `material` rule needs an active material and keeps working after the material is retired; a `partbookCategory` rule needs a 24 hex id of a category partbook has (400), and returns 503 `upstream_unavailable` or 504 `upstream_timeout` when partbook cannot answer | `TestBOMSpareRules`, `TestBOMPartbookCategoryRules`, `TestBOMPartbookOutage` |
| Spare rule create, update and delete write audit log lines (and overrides do not) | `TestBOMSpareRules` |
| A viewer reads totals, overrides and rules but cannot write them (403); an editor writes; a `private` project is 404 to non-members; a `public` project is readable anonymously | `TestBOMTotalsPermissions` |

## Custom purchased parts and partbook

| Acceptance item | Tests (file) |
| --- | --- |
| Linking a custom part turns every draft reference into the partbook part; where the assembly already has that part the quantities (and notes) merge; the partbook override wins over the custom one; audit `custom_part_link` | `TestBOMLinkCustomPart` (`internal/api/bompartbook_test.go`) |
| A merge beyond 9999 pieces or 500 note characters returns 400 and changes nothing | `TestBOMLinkMergeLimits` |
| A linked custom part cannot be changed or used by a new line (409 `custom_part_linked`) | `TestBOMLinkCustomPart`, `TestBOMCustomParts` (`bom_test.go`) |
| Releases made before a link are unchanged | `TestBOMReleaseIsFrozen` (`internal/api/bomreleases_test.go`) |
| Adding a `partbook` line checks the part and fills the cache (category path, specifications, all active manufacturer and supplier parts with company names); unknown parts return 400; lines and totals show the cache without calling partbook | `TestBOMPartbookLines`; `TestFetchPart`, `TestFetchPartDetails`, `TestFetchPartNewParameter` (`internal/partbook/client_test.go`) |
| A cached part without current details (cached before they existed, or last written by an older version) shows `brand` and `model` until it is read again; releases keep what they were made with | `TestBOMPartbookOldCacheRow`, `TestBOMPartbookRowFromOlderVersion` (`bompartbook_test.go`) |
| A shared release has the same partbook details as for a member | `TestSharedReleasePartbookDetails` (`bomshare_test.go`) |
| With partbook down, a `partbook` line with a bad `childId`, quantity or parent returns 400 and a duplicate returns 409 `line_exists`; only a valid request returns 503 | `TestBOMPartbookLineLocalChecksFirst` (`bompartbook_test.go`) |
| With partbook answering 500 or timing out, adding a partbook line, linking, refreshing, searching and adding a category rule return 503 or 504; reading the draft, lines and totals and adding item lines work | `TestBOMPartbookOutage`, `TestBOMPartbookTokenFailure`; `TestErrors` (`client_test.go`) |
| A part partbook answers 404 for is kept in the cache with `status` `missing`; refresh counts it and leaves the draft version | `TestBOMPartbookRefreshAndMissing` |
| Releasing with partbook answering 500 or timing out returns 503 or 504 and releases nothing; a draft without partbook parts releases without calling partbook | `TestBOMReleasePartbook`, `TestBOMReleasePartbookNotConfigured` (`bomreleases_test.go`) |
| A part partbook answers 404 for at release time is marked `missing` and listed in the release's `warnings` | `TestBOMReleasePartbook` |
| Without `PARTBOOK_BASE_URL` the service starts and partbook operations return 503; with it but without `OIDC_SERVICE_CLIENT_ID` startup fails | `TestBOMPartbookNotConfigured`, `TestBOMPartbookLinesUnavailable` (`bom_test.go`), `TestPartbookSettings` (`internal/config/config_test.go`), `TestPartbookWithoutClientIDExitsOne` (`cmd/part-numbers/main_test.go`) |
| The service token is requested with client credentials, cached until 30 s before expiry, shared by concurrent callers and never logged | `TestTokenIsCachedAndRefetched`, `TestConcurrentCallersShareOneTokenFetch`, `TestTokenFailureIsNotCached` (`client_test.go`), `TestBOMPartbookTokenFailure` |
| The token request authenticates with `client_secret_basic` (form encoded); the body carries no credentials | `TestTokenRequestUsesBasicAuthOnly`, `TestFetchPart` (`client_test.go`) |
| A 400 from partbook returns 500 `internal_error`, logged as an error without token or search text | `TestBOMPartbookRejectedRequest`, `TestErrors` (`client_test.go`) |
| A user-supplied id partbook answers `not_found` for returns 400 with field code `not_found`: `childId` (new line), `partbookId` (link), `targetId` (category rule) | `TestBOMPartbookLines`, `TestBOMLinkCustomPart`, `TestBOMPartbookCategoryRules` |
| Calls to partbook carry the `X-Request-ID` of the request being served | `TestBOMPartbookForwardsRequestID` |
| A 401 from partbook drops the cached token; the request is not retried | `TestUnauthorizedDropsToken` |
| `PARTBOOK_BASE_URL` is the root URL; a trailing slash is allowed and a value ending in `/api/v1` stops startup | `TestPartbookBaseURLIsTheRoot` (`config_test.go`), `TestBaseURLTrailingSlash` (`client_test.go`) |
| Search needs `bom:edit` on some project (403 otherwise, 401 anonymous) and does not write the cache | `TestBOMPartbookSearch` |
| The category list is readable by any signed-in caller (401 anonymous, 403 `missing_role`), keeps partbook's order, has `parentId` `null` at the top level, is `[]` when empty and does not write the cache | `TestPartbookCategories`, `TestPartbookCategoriesEmpty`, `TestPartbookCategoriesAccess` (`bompartbook_test.go`); `TestListCategories` (`client_test.go`) |
| The category list returns 503 when partbook fails, answers 404 or is not configured, 504 when it times out and 500 when it answers 400 | `TestPartbookCategoriesFailures` |
| A token or discovery call that times out returns 504 `upstream_timeout`; one that fails otherwise returns 503 | `TestPartbookTokenTimeout` (`bompartbook_test.go`); `TestTokenTimeout`, `TestTokenFailureIsNotCached` (`client_test.go`), `TestBOMPartbookTokenFailure` |

## BOM releases

Tests are in `internal/api/bomreleases_test.go`.

| Acceptance item | Tests |
| --- | --- |
| A part with a total above 0 and no `revision` returns 409 `release_blocked`, `problems` listing every such part; parts with total 0 are not checked | `TestBOMReleaseBlocked` |
| A draft without lines (also one never written), an obsolete assembly or child and a line outside the subtree block the release; all problems are listed at once | `TestBOMReleaseBlocked`, `TestBOMReleaseObsoleteParent` |
| Without `If-Match` 428; with a stale or weak draft `ETag` 412; a release increases the draft version | `TestBOMReleasePreconditionsAndValidation`, `TestBOMReleaseIsFrozen` |
| `label` at most 100 and `note` at most 2000 characters; unknown fields and a missing body return 400 | `TestBOMReleasePreconditionsAndValidation` |
| After renaming items and materials and changing revisions, lines, overrides, rules, custom parts and the partbook cache, a release and its totals are unchanged | `TestBOMReleaseIsFrozen` |
| Release numbers are consecutive: major, minor, minor, major, minor gives 1, 1.1, 1.2, 2, 2.1; no `kind` is major, another value or a minor release before the first major one returns 400 | `TestBOMReleaseNumbers` |
| Releases and drafts numbered 1, 2, 3 by an older version are converted at start, also after an interrupted run | `TestMigrateReleaseNumbers` (`internal/store/migrate_test.go`) |
| Of two concurrent releases with the same `ETag`, on one or two replicas, exactly one succeeds | `TestBOMConcurrentReleases` |
| Custom parts not linked, inactive and missing partbook parts do not block and are listed in `warnings` | `TestBOMReleaseIsFrozen`, `TestBOMReleasePartbook` |
| The list is newest first with cursor pages and no snapshots; an unknown `releaseNo`, or one not written the standard way (`1.0`, `01`, `v1`), is 404 | `TestBOMReleaseIsFrozen`, `TestBOMReleaseNumbers` |
| A release writes the audit log line `bom_release` | `TestBOMReleaseIsFrozen` |
| `PATCH` changes or clears the `label` only; the note and snapshot stay, the draft version does not move, and `note` or other fields, or a label over 100 characters, return 400 | `TestBOMReleaseRename` |
| Releases carry `version`, also for anonymous readers, and single reads and writes send it as `ETag`; renaming without `If-Match` is 428, with a stale tag 412, and a request that changes nothing keeps the version | `TestBOMReleaseRename`, `TestBOMReleasePermissions` |
| Of two concurrent renames with the same `ETag` exactly one succeeds | `TestBOMConcurrentReleaseRenames` |
| Renaming needs `bom:release` (editor 403, unknown release 404) and writes the audit log line `bom_release_rename` only when the label changes | `TestBOMReleaseRename` |
| A viewer lists and reads releases but cannot release, nor can an editor (403); an admin releases; a `private` project is 404 to non-members; anonymous reads of a `public` project omit `releasedBy` | `TestBOMReleasePermissions` |

Share links (tests in `internal/api/bomshare_test.go`):

| Acceptance item | Tests |
| --- | --- |
| Only `bom:release` (reviewer or admin) creates, reads and revokes the link of a release, also in a `private` project (viewer and editor 403, non-member 404, anonymous 401); a release has one link (409 `share_link_exists`), also under concurrent creates; an unknown `releaseNo` is 404 | `TestShareLinkManagement`, `TestReviewerSharesPrivateRelease`, `TestShareLinkConcurrentCreate` |
| Anyone holding the token reads that release, of a `private` project too, without `releasedBy`; `Authorization` is ignored; no other release and not the draft can be reached; responses carry `Cache-Control: no-store`, `X-Robots-Tag: noindex` and `Referrer-Policy: no-referrer` | `TestShareLinkPublicRead` |
| Unknown, malformed and revoked tokens give the same 404; a link created after a revoke has a new token | `TestShareLinkPublicRead`, `TestShareLinkManagement` |
| With `SHARE_LINKS_ENABLED=false` creating returns 400 and links return 404, while reading and revoking them still works; links work again when it is turned on | `TestShareLinksDisabled` |
| In an archived organization creating returns 409 `org_archived`, an existing link still reads, and `bom:release` can revoke it | `TestShareLinkArchivedOrg` |
| Creating and revoking write the audit log lines `bom_share_link_create` and `bom_share_link_delete`; the token appears in no log line | `TestShareLinkManagement` |
| Every link has its own `ETag`; revoking without `If-Match` is 428, and with the tag of an earlier link 412, leaving the current link in place | `TestShareLinkRevokePrecondition` |
| The database holds no readable token; after `SHARE_LINK_KEY` is changed or removed a link still reads and can be revoked, and its `token` is `null` | `TestShareLinkTokenStorage`, `TestShareLinkKey` (`internal/config`) |

## Numbering schemes

| Acceptance item | Tests (file) |
| --- | --- |
| Creating a project without `scheme` gives `xxyy`; any other value returns 400 with an error on `details.fields.scheme` | `TestCreateProject` (`projects_test.go`), `TestSchemeNotRegisteredByDefault` (`partnumbers_test.go`) |
| Updating a project with `scheme` returns 400 | `TestUpdateProject` (`projects_test.go`) |
| The test-only serial scheme runs the whole flow (create, allocate, tree, reparent, obsolete and restore, `folderPath`, lookup by an old prefix) without changes to shared code | `TestSerialSchemeEndToEnd` (`partnumbers_test.go`), `TestSerialThroughInterface` (`internal/scheme/xxyy_test.go`) |
| With `xxyy` and serial projects side by side, `/part-numbers/{partNumber}` resolves each correctly | `TestSerialSchemeEndToEnd` (`partnumbers_test.go`) |
| With prefixes `ab` and `ab-cd`, `ab-cd-P-0401` resolves to `ab-cd` | `TestPartNumberLongestPrefixWins` (`partnumbers_test.go`), `TestSplitPartNumber` (`numbering_test.go`) |
| A prefix change rewrites no item document | `TestPrefixChangeWritesNoItemsAndKeepsAliases` (`prefix_test.go`), `TestPartNumberAfterPrefixChange` (`partnumbers_test.go`) |

## General

| Acceptance item | Tests (file) |
| --- | --- |
| A key with upper case or `-` returns 400 (orgs and projects) | `TestOrgLifecycleAndConditionalRequests` (`orgs_test.go`), `TestCreateProject` (`projects_test.go`), `TestValidateKey` (`numbering_test.go`) |
| A `PLATFORM_MODE` other than `standalone` fails startup with exit 1 | `TestPlatformModeNotStandaloneExitsOne` (`cmd/part-numbers/main_test.go`, runs `main()` in a child process and checks the exit code and stderr), `TestPlatformModeIntegratedRejected` (`internal/config/config_test.go`) |

## Deliverables and contract test

| Item | Test or check |
| --- | --- |
| Every request and response matches `api/openapi.yaml` | Built into `apitest.Env.Do` (`internal/testutil/apitest`); every API test goes through it |
| Every operation in openapi.yaml has a registered route, and every route has an operation | `TestOpenAPIMatchesRoutes` (`internal/api/contract_test.go`) |
| Every operation is called at least once with one of its documented status codes | Checked by the `internal/api` `TestMain` after all tests pass (`contract_test.go`, `helpers_test.go`); skipped with `-run` or `-short` |
| openapi.yaml passes lint | The CI `openapi` job |
| Docs, `.env.example`, Dockerfile, CI | Files present; the CI `docker` job checks that the image builds |
