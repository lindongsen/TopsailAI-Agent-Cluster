package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ModelProfile is one selectable model configuration an Endpoint offers for a
// session.
//
// It is an Endpoint-scoped opaque resource, exactly like Session and HistoryRow:
// the cluster mints the identifier and the provider's own name, index and file
// path never appear on the wire. A profile is addressed by ModelProfileID and
// nothing else, so a second adapter can supply profiles without the Server, the
// schema or the CLI learning anything about how they are stored.
type ModelProfile struct {
	// ModelProfileID is the opaque cluster identifier the Endpoint minted for
	// this provider entry. It is never a provider name, a provider index or a
	// provider file path, and it is the only addressing key a caller may use.
	ModelProfileID string `json:"model_profile_id"`
	// ProviderDisplayName is the provider's own model label, descriptive only:
	// the cluster never parses it, and it is never an addressing key.
	ProviderDisplayName string `json:"provider_display_name,omitempty"`
	// CurrentState reports whether the session is using this profile now. It is
	// an observation, not a stored fact: the catalog read derives it, so no
	// second source of truth exists that could disagree with the provider.
	//
	// It is a closed-vocabulary string rather than a bool because a bool cannot
	// express "not observed". A provider document that carries no current-model
	// field would then be forced into a definite "no", which states that the
	// session is not using the profile when the truth is that nobody looked.
	CurrentState string `json:"current_state"`
	// Available reports whether the profile can be selected right now.
	Available bool `json:"available"`
	// UnavailableReason is a bounded standard reason code when Available is
	// false. It is provider-neutral; the adapter keeps its own detail local.
	UnavailableReason string `json:"unavailable_reason,omitempty"`
}

// ModelCatalogQuery bounds one model-catalog read for one session.
//
// The target is the standard CommandTarget, so a catalog read addresses a session
// exactly the way every other session-scoped operation does. A catalog read is
// read-only, so it does not require a generation: an unverified session can still
// be asked which profiles it offers, and only a selection needs a live target.
//
// ProviderSessionID and ProviderPID carry the provider's own identity for the
// session, which the caller already holds from the committed inventory. They travel
// because the alternative is worse in both directions: an adapter that receives only
// the opaque cluster identifier must reverse-resolve it, and a provider that receives
// only a session identifier cannot address a session that owns several rows. The two
// are optional so a caller that has no inventory row still reaches the adapter, which
// then resolves the target itself.
type ModelCatalogQuery struct {
	Target CommandTarget `json:"target"`
}

// ModelCatalog is one bounded read of the profiles a session can select.
//
// An empty Profiles list is a real answer meaning "this session offers no
// selectable profile". It is deliberately different from an Endpoint that cannot
// answer at all, which reports ModelCatalogUnsupported instead. Collapsing the
// two would make an unconfigured adapter look like a session with no options.
type ModelCatalog struct {
	Profiles []ModelProfile `json:"profiles"`
	// CurrentProfileID names the profile the session is using now. It is empty
	// when the provider reported no current profile, which is an observation and
	// not an error.
	CurrentProfileID string `json:"current_profile_id,omitempty"`
	// ObservedAtMS is when the Endpoint observed this catalog, in UTC epoch
	// milliseconds. A catalog is a live read, so it is never a stored projection.
	ObservedAtMS int64 `json:"observed_at_ms"`
	// Truncated reports that the provider returned its own capped window rather
	// than every profile that exists, so a bounded window is never presented as a
	// complete catalog.
	Truncated bool `json:"truncated,omitempty"`
	// ErrorCode is a bounded standard error code when the read could not answer.
	ErrorCode string `json:"error_code,omitempty"`
}

// ModelSelectRequest asks one session to switch to a profile.
//
// The payload carries the opaque profile identifier and nothing else. It never
// carries a provider name, a provider index or a provider credential, so the
// Server validates a standard shape and never forwards provider vocabulary.
type ModelSelectRequest struct {
	ModelProfileID string `json:"model_profile_id"`
	// DurationMS is the requested temporary interval. It is Cluster control
	// metadata and is removed before an adapter invokes its Provider.
	DurationMS int64 `json:"duration_ms,omitempty"`
	// ExpiresAtMS is the absolute UTC epoch-millisecond expiry. Carrying the
	// absolute value makes command replay and Endpoint admission deterministic.
	ExpiresAtMS int64 `json:"expires_at_ms,omitempty"`
}

// ModelPendingRevert is the bounded, provider-neutral view of one Endpoint-owned
// temporary model restore.
type ModelPendingRevert struct {
	SessionResourceID string `json:"session_resource_id"`
	PreviousProfileID string `json:"previous_profile_id"`
	SelectedProfileID string `json:"selected_profile_id"`
	ExpiresAtMS       int64  `json:"expires_at_ms"`
	Status            string `json:"status"`
	LastError         string `json:"last_error,omitempty"`
	UpdatedAtMS       int64  `json:"updated_at_ms"`
}

// ModelPendingQuery reads one session slot. A session ID is required so the
// read stays bounded and cannot become an Endpoint-wide export.
type ModelPendingQuery struct {
	SessionResourceID string `json:"session_resource_id"`
}

// ModelPendingResult returns one row when present. Found distinguishes no row
// from a zero-valued row, and ErrorCode carries transport/policy refusal.
type ModelPendingResult struct {
	Found     bool                `json:"found"`
	Revert    *ModelPendingRevert `json:"revert,omitempty"`
	ErrorCode string              `json:"error_code,omitempty"`
}

// Standard model-catalog error codes. They are provider-neutral: an adapter maps
// its own vocabulary onto these values and keeps provider detail local.
const (
	// ModelCatalogUnsupported means no configured adapter can answer this query.
	// It is reported instead of an empty catalog, because an empty catalog would
	// read as "this session offers no profile", which is a different claim.
	ModelCatalogUnsupported = "model_catalog_unsupported"
	// ModelCatalogProviderError means the adapter's provider call failed.
	ModelCatalogProviderError = "provider_error"
	// ModelCatalogTooLarge means the provider document exceeded a bound.
	ModelCatalogTooLarge = "model_catalog_too_large"
)

// Standard pending-revert status values.
const (
	// ModelRevertPending means the Endpoint still owns an unexpired or due restore.
	ModelRevertPending = "pending"
	// ModelRevertFired means the previous profile was restored and re-observed.
	ModelRevertFired = "fired"
	// ModelRevertFailed means restore execution or verification failed.
	ModelRevertFailed = "failed"
	// ModelRevertSuperseded means a newer model choice replaced the temporary one.
	ModelRevertSuperseded = "superseded"
	// ModelRevertSkipped means the original live session no longer exists.
	ModelRevertSkipped = "skipped"
)

// Standard model-selection error codes.
const (
	// ModelSelectUnknownProfile means the requested profile identifier is not one
	// this Endpoint minted. It is rejected before any provider call, so an
	// unknown identifier can never reach a provider as a guess.
	ModelSelectUnknownProfile = "unknown_model_profile"
	// ModelSelectUnavailable means the profile exists but cannot be selected now.
	ModelSelectUnavailable = "model_profile_unavailable"
)

// Standard model-profile unavailable reason codes.
const (
	// ModelProfileDisabled means the provider reports the entry as disabled.
	ModelProfileDisabled = "disabled"
	// ModelProfileUnsupportedProtocol means the provider cannot run this entry.
	ModelProfileUnsupportedProtocol = "unsupported_protocol"
)

// Standard model-profile current-state values. The vocabulary is closed, because
// the value states a fact about the session and a free-form string would let an
// adapter invent a fourth answer the renderer cannot interpret.
//
// ModelCurrentUnknown is a first-class value rather than an absent field. A
// provider that reports no current-model information has not observed that the
// session is using nothing; it has observed nothing at all, and the two claims
// need different wording because only one of them is a fact about the session.
const (
	// ModelCurrentYes means the session is using this profile now.
	ModelCurrentYes = "yes"
	// ModelCurrentNo means the session is not using this profile.
	ModelCurrentNo = "no"
	// ModelCurrentUnknown means the Endpoint did not observe which profile the
	// session is using. It is never a failure and never a definite negative.
	ModelCurrentUnknown = "unknown"
)

// ValidateModelCurrentState rejects a current state outside the closed
// vocabulary instead of guessing what an unknown value was meant to mean.
func ValidateModelCurrentState(value string) error {
	switch value {
	case ModelCurrentYes, ModelCurrentNo, ModelCurrentUnknown:
		return nil
	default:
		return fmt.Errorf("invalid model current state %q", value)
	}
}

// Bounds for one model catalog read. They are deliberately small: a catalog is an
// operator-facing menu, not a bulk export.
const (
	// MaxModelProfiles bounds the accepted profile count.
	MaxModelProfiles = 1000
	// MaxModelCatalogBytes bounds the accepted provider document size.
	MaxModelCatalogBytes = 256 << 10
	// MaxModelDisplayNameBytes bounds one display name.
	MaxModelDisplayNameBytes = 256
	// MaxModelProfileIDBytes bounds one opaque profile identifier. It is a
	// separate bound from the display name because the two are different things:
	// an identifier is minted by the Endpoint and never shown as a label, so a
	// display-name limit would silently constrain a value no operator ever reads.
	MaxModelProfileIDBytes = 256
	// MaxModelRevertErrorBytes bounds one operator-visible terminal diagnostic.
	MaxModelRevertErrorBytes = 1024
	// MaxTemporaryModelDurationMS prevents a forgotten timer from becoming an
	// effectively permanent second source of model configuration.
	MaxTemporaryModelDurationMS = int64(30 * 24 * 60 * 60 * 1000)
	// MaxModelExpiryClockSkewMS accepts only small transport/admission delay when
	// duration and absolute expiry are both supplied.
	MaxModelExpiryClockSkewMS = int64(30 * 1000)
)

// ModelSelectPayloadVersion is the original permanent-selection payload schema.
const ModelSelectPayloadVersion = "1"

// ModelSelectTemporaryPayloadVersion adds Endpoint-owned temporary selection
// metadata while keeping the Provider payload unchanged.
const ModelSelectTemporaryPayloadVersion = "2"

// ValidateModelSelectPayload validates the standard payload of agent.model.select.
//
// The payload carries exactly one opaque profile identifier. Unknown fields are
// rejected rather than ignored, because the payload is the only place a caller
// could try to smuggle provider vocabulary onto the wire: a provider model name, a
// provider index or a provider credential would otherwise travel as an extra key
// and be forwarded verbatim by an adapter that decodes loosely. Rejecting the
// shape keeps the contract closed, so the Server validates a standard document and
// never forwards provider vocabulary.
func ValidateModelSelectPayload(payload []byte) (ModelSelectRequest, error) {
	return ValidateModelSelectPayloadVersion(payload, ModelSelectPayloadVersion, 0)
}

// ValidateModelSelectPayloadVersion validates one advertised payload version.
// nowMS is required for version 2 so duration and expiry describe the same timer.
func ValidateModelSelectPayloadVersion(payload []byte, version string, nowMS int64) (ModelSelectRequest, error) {
	var request ModelSelectRequest
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return ModelSelectRequest{}, fmt.Errorf("decode model select payload: %w", err)
	}
	if strings.TrimSpace(request.ModelProfileID) == "" {
		return ModelSelectRequest{}, errors.New("model_profile_id is required")
	}
	if len(request.ModelProfileID) > MaxModelProfileIDBytes {
		return ModelSelectRequest{}, fmt.Errorf("model_profile_id exceeds %d bytes", MaxModelProfileIDBytes)
	}
	switch version {
	case ModelSelectPayloadVersion, "v1":
		if request.DurationMS != 0 || request.ExpiresAtMS != 0 {
			return ModelSelectRequest{}, errors.New("temporary model selection requires payload version 2")
		}
	case ModelSelectTemporaryPayloadVersion:
		if request.DurationMS == 0 && request.ExpiresAtMS == 0 {
			return request, nil
		}
		if request.DurationMS < 1 || request.DurationMS > MaxTemporaryModelDurationMS {
			return ModelSelectRequest{}, fmt.Errorf("duration_ms must be between 1 and %d", MaxTemporaryModelDurationMS)
		}
		if nowMS < 1 {
			return ModelSelectRequest{}, errors.New("current timestamp is required for temporary model selection")
		}
		if request.ExpiresAtMS <= nowMS {
			return ModelSelectRequest{}, errors.New("expires_at_ms must be in the future")
		}
		delta := request.ExpiresAtMS - nowMS - request.DurationMS
		if delta < -MaxModelExpiryClockSkewMS || delta > MaxModelExpiryClockSkewMS {
			return ModelSelectRequest{}, errors.New("duration_ms and expires_at_ms do not agree")
		}
	default:
		return ModelSelectRequest{}, fmt.Errorf("unsupported model select payload version %q", version)
	}
	return request, nil
}

// ValidateModelRevertStatus rejects status values outside the closed vocabulary.
func ValidateModelRevertStatus(status string) error {
	switch status {
	case ModelRevertPending, ModelRevertFired, ModelRevertFailed, ModelRevertSuperseded, ModelRevertSkipped:
		return nil
	default:
		return fmt.Errorf("invalid model revert status %q", status)
	}
}
