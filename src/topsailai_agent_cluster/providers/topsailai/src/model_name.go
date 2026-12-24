package main

import (
	"encoding/json"
	"strings"
)

const (
	// maxSessionModelNameBytes bounds the model name carried in session
	// attributes. It matches the bound the model registry applies to one entry
	// name, so the column and the catalog cannot disagree about how long a model
	// name may be.
	maxSessionModelNameBytes = 256
	// runtimeModelUnavailable is the literal the provider publishes for
	// runtime.data.model.name when the live attribute is missing or null. It is a
	// sentinel rather than a name, so it is treated as "no value" and the metafile
	// fallback applies.
	runtimeModelUnavailable = "unavailable"
)

// workspaceMetafile is the two fields this provider reads from one row's metafile
// record. The rest of the record is provider detail the Cluster never models.
type workspaceMetafile struct {
	ModelName string `json:"model_name"`
}

// runtimeModel is the model observation inside one row's runtime envelope.
type runtimeModel struct {
	Name string `json:"name"`
}

// rowModelName resolves the model name one workspace row is using now.
//
// The precedence is runtime first, metafile second, and it mirrors the core CLI
// rule for the same document. The runtime value is read directly from the live
// process, so it is the current truth; the metafile is written when the session
// metadata is created and refreshed on a model switch, so it is the fallback for
// a row whose process cannot be asked. The provider emits the literal
// `unavailable` in runtime.data.model.name when the attribute is missing or null,
// which is a sentinel rather than a name and therefore also falls through.
//
// The item's top-level `model_name` is deliberately NOT used. It is the
// session-database column merged in from a batched lookup, it is absent on task
// rows, and on live data it disagrees with both sources above.
//
// An empty return means neither source reported a usable name. That is absence,
// not an empty model, and a consumer must render it as unknown rather than as a
// value nobody reported.
func rowModelName(item workspaceItem) string {
	if name := runtimeRowModelName(item.Runtime); name != "" {
		return boundedString(name, maxSessionModelNameBytes)
	}
	return boundedString(metafileRowModelName(item.Metafile), maxSessionModelNameBytes)
}

// runtimeRowModelName reads the model name from one row's runtime envelope.
//
// The envelope is checked the same way the message counts are: State must be
// "ok", Data must be present and OK, and the model observation must carry a real
// name. Anything else means the runtime had no value for this row, which is a
// normal condition and never an error.
func runtimeRowModelName(raw json.RawMessage) string {
	envelope, err := decodeRuntimeEnvelope(raw)
	if err != nil || envelope.State != "ok" || envelope.Data == nil || !envelope.Data.OK || envelope.Data.Model == nil {
		return ""
	}
	name := strings.TrimSpace(envelope.Data.Model.Name)
	if name == "" || name == runtimeModelUnavailable {
		return ""
	}
	return name
}

// metafileRowModelName reads the model name from one row's metafile record.
//
// The record is kept as raw bytes on the row because the detail seam forwards the
// provider's own bytes; a record that is absent, null or malformed yields no name
// rather than failing the row.
func metafileRowModelName(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var metafile workspaceMetafile
	if json.Unmarshal(raw, &metafile) != nil {
		return ""
	}
	return strings.TrimSpace(metafile.ModelName)
}
