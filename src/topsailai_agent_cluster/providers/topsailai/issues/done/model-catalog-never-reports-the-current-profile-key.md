---
maintainer: AI
author: DawsonLin
status: resolved
created: 2026-11-30
---

# The model catalog never reports which profile is current

## Symptom

`model.catalog` returns every profile with a correct per-profile `current_state`, but the document's
`current_provider_resource_key` is always absent. The Cluster adapter maps that field into
`ModelCatalog.CurrentProfileID`, so the standard document always carries an empty
`current_profile_id`, even when one profile is marked `current_state: yes`.

## Root cause

`modelResult` (`providers/topsailai/src/query.go:117-122`) declares
`CurrentProviderResourceKey`, and `internal/adapter/genericcli/adapter.go:512` consumes it to populate
`CurrentProfileID`. No provider code assigns the field: `modelResult` (`query.go:452-478`) builds
`Profiles` and `ObservedAtMS` and returns without setting it.

The value is available at the call site. `onlineModels` decodes `document.CurrentModel` and passes it
to `modelResult` as `currentName`, and `modelCurrentState` already compares each profile name against
it. The current profile's provider key is therefore derivable from the same comparison that produces
`current_state`.

## Impact

The interactive catalog table is unaffected, because `modelCatalogCells` renders the marker from each
row's `CurrentState` (`internal/tui/model_catalog.go:148-156`), not from `CurrentProfileID`. The
defect is visible in the `--json` document and to any consumer that reads `current_profile_id` instead
of scanning the rows.

## Fix

Set `CurrentProviderResourceKey` in `modelResult` to the provider key of the single profile whose
`current_state` is `yes`, and leave it empty when no profile is current or when the observation is
unknown. Two profiles marked current must be refused rather than resolved to the first, because
"which profile is in use" has exactly one answer.

## Related

Found while fixing `model-catalog-omits-is-task-for-member-agent.md`. It is a separate defect with a
separate cause, so it is recorded rather than folded into that fix.
