package tui

import (
	"context"
	"fmt"
	"io"
	"strings"

	"topsailai_agent_cluster/internal/protocol"
)

// PersonalizationQuerier reads the personalization one Endpoint injects.
//
// It is a separate optional interface rather than a CommandAPI method, for the same
// reason ModelRegistryQuerier is one: a personalization read is a live Endpoint read
// that only a client holding the personalization seam can serve, and adding it to
// CommandAPI would force every existing test double to implement a method it never
// calls.
type PersonalizationQuerier interface {
	GetPersonalization(context.Context, string) (protocol.Personalization, error)
}

// PersonalizationViewRow is one rendered personalization file row.
//
// No is the row number an operator would type if this surface ever selected a row.
// It is assigned at render time and never travels on the wire, exactly as the model
// registry's row number is.
type PersonalizationViewRow struct {
	No        int    `json:"no"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	Readable  bool   `json:"readable"`
	ReadError string `json:"read_error,omitempty"`
	Content   string `json:"content,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// PersonalizationView is one rendered personalization document for one Endpoint.
//
// The view carries the assembled content because the operator's question is "what
// does this machine add to an agent's prompt", and a list of paths alone does not
// answer it. The content is bounded per file by the Endpoint, so a view can never
// carry an unbounded document.
type PersonalizationView struct {
	EndpointID   string                   `json:"endpoint_id"`
	Rows         []PersonalizationViewRow `json:"rows"`
	ObservedAtMS int64                    `json:"observed_at_ms,omitempty"`
}

// NewPersonalizationView binds one Endpoint answer to the Endpoint it was read for
// and assigns the row numbers.
//
// The view is a pure function of its inputs: it performs no read and no mapping, so
// a rendering defect cannot be mistaken for an Endpoint defect.
func NewPersonalizationView(endpointID string, document protocol.Personalization) PersonalizationView {
	view := PersonalizationView{
		EndpointID:   endpointID,
		Rows:         make([]PersonalizationViewRow, 0, len(document.Files)),
		ObservedAtMS: document.ObservedAtMS,
	}
	for index, file := range document.Files {
		view.Rows = append(view.Rows, PersonalizationViewRow{
			No:        index + 1,
			Path:      file.Path,
			SizeBytes: file.SizeBytes,
			Readable:  file.Readable,
			ReadError: file.ReadError,
			Content:   file.Content,
			Truncated: file.Truncated,
		})
	}
	return view
}

// personalizationColumns is the column layout of one personalization render.
//
// It reuses the session catalog's column keys and caps, so the table lines up with
// the other Endpoint-scoped reads an operator has already read.
var personalizationColumns = []tableColumn{
	{key: columnNo, header: "NO", cap: 4},
	{key: "path", header: "PATH", cap: 48, wide: true},
	{key: "size", header: "SIZE", cap: 12},
	{key: "readable", header: "READABLE", cap: 12, warn: true},
}

// RenderPersonalization writes one personalization document.
//
// The table states which files are configured and whether each could be read. The
// content is printed after the table, because a table cell cannot carry a markdown
// body and an operator who asked what the machine injects needs the body, not only
// the path.
func RenderPersonalization(out io.Writer, view PersonalizationView, options TableOptions) error {
	columns := personalizationColumns
	headers := columnHeaders(columns)
	cells := make([][]string, len(view.Rows))
	states := make([][]string, len(view.Rows))
	rowStyles := make([]string, len(view.Rows))
	for i, row := range view.Rows {
		cells[i] = projectCells(personalizationCells(row), columns)
		states[i] = make([]string, len(columns))
		for j, column := range columns {
			switch column.key {
			case "readable":
				states[i][j] = personalizationReadableState(row)
			default:
				states[i][j] = "ok"
			}
		}
		rowStyles[i] = stateStyle(personalizationReadableState(row))
	}
	widths := measureColumns(cells, columns, options.Full)
	if err := writeTable(out, headers, cells, states, rowStyles, widths, columns, options); err != nil {
		return err
	}
	return writePersonalizationBodies(out, view)
}

// personalizationCells builds the value of every column for one row.
func personalizationCells(row PersonalizationViewRow) map[string]string {
	return map[string]string{
		columnNo:   fmt.Sprintf("%d", row.No),
		"path":     row.Path,
		"size":     formatPersonalizationSize(row.SizeBytes),
		"readable": personalizationReadableLabel(row),
	}
}

// personalizationReadableState maps one row onto the table state vocabulary.
func personalizationReadableState(row PersonalizationViewRow) string {
	if row.Readable {
		return "ok"
	}
	if row.Truncated {
		return "warn"
	}
	return "error"
}

// writePersonalizationBodies prints each readable file body after the table.
//
// The bodies are printed rather than folded into the table because a table cell
// cannot carry a markdown body, and an operator who asked what the machine injects
// needs the body, not only the path.
func writePersonalizationBodies(out io.Writer, view PersonalizationView) error {
	for _, row := range view.Rows {
		if !row.Readable || row.Content == "" {
			continue
		}
		_, err := fmt.Fprintf(out, "\n--- %s ---\n%s\n", row.Path, strings.TrimRight(row.Content, "\n"))
		if err != nil {
			return err
		}
	}
	return nil
}

// formatPersonalizationSize renders one file size. A negative value means the size
// could not be read, and it is reported as unknown rather than as zero, because zero
// is a measurement nobody made.
func formatPersonalizationSize(size int64) string {
	if size < 0 {
		return "-"
	}
	return fmt.Sprintf("%d", size)
}

// personalizationReadableLabel states whether one file could be read.
func personalizationReadableLabel(row PersonalizationViewRow) string {
	if row.Readable {
		return "yes"
	}
	if row.Truncated {
		return "partial"
	}
	return "no"
}

// PersonalizationError maps one Endpoint-reported personalization failure onto
// operator-facing text.
func PersonalizationError(endpointID, code string) error {
	switch code {
	case protocol.PersonalizationTooLarge:
		return fmt.Errorf("endpoint %q personalization exceeded the configured bound; reduce the configured files or their size", endpointID)
	case "endpoint_unavailable":
		return fmt.Errorf("endpoint %q is not connected, so its personalization cannot be read", endpointID)
	case protocol.CredentialRejected:
		return fmt.Errorf("endpoint %q rejected the caller credential", endpointID)
	case protocol.PolicyDenied:
		return fmt.Errorf("operation personalization.read is not permitted for this endpoint token on %q", endpointID)
	default:
		return fmt.Errorf("endpoint %q personalization read failed (%s)", endpointID, code)
	}
}

// interactivePersonalization reads and renders the personalization one endpoint
// injects into an agent's system prompt.
//
// It follows interactiveLaunchProfile exactly, because the two answer the same
// kind of question about the same kind of subject: a machine-scoped read that
// needs one endpoint and nothing else.
func interactivePersonalization(parent context.Context, api InteractiveAPI, state *interactiveState, rest string, lines <-chan lineReadResult, trustedOut, diagnostics io.Writer, options InteractiveOptions) error {
	if err := rejectInteractiveOption("personalization", rest); err != nil {
		return err
	}
	fields := strings.Fields(rest)
	if len(fields) > 1 {
		return fmt.Errorf("usage: personalization [endpoint]")
	}
	target := ""
	if len(fields) == 1 {
		target = fields[0]
	}
	querier, ok := api.(PersonalizationQuerier)
	if !ok {
		return fmt.Errorf("personalization is unavailable: this client cannot query the endpoint personalization")
	}
	// The endpoint prompt waits for a human, so it runs on the parent context: a
	// command budget would expire while the operator is still reading the list and
	// would abort the REPL instead of the prompt. The bounded budget starts after
	// the endpoint is known, because only the endpoint read is command work.
	endpointID, err := liveReadEndpointID(parent, api, state, "personalization", target, lines, trustedOut, trustedOut, options.Color)
	if err != nil {
		return err
	}
	// An empty identifier means the operator cancelled the endpoint prompt, so
	// there is nothing to read and no diagnostic to print.
	if endpointID == "" {
		return nil
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	document, err := querier.GetPersonalization(ctx, endpointID)
	if err != nil {
		return err
	}
	if document.ErrorCode != "" {
		return PersonalizationError(endpointID, document.ErrorCode)
	}
	view := NewPersonalizationView(endpointID, document)
	if len(view.Rows) == 0 {
		// No configured file is a real answer, so it is stated plainly instead of
		// rendering an empty table that looks like a rendering fault.
		_, err := fmt.Fprintf(diagnostics, "endpoint %q injects no personalization; set PERSONALIZATION_FILES on the endpoint before launching an agent\n", endpointID)
		return err
	}
	tableOptions := TableOptionsFor(trustedOut)
	tableOptions.Color = options.Color
	return RenderPersonalization(trustedOut, view, tableOptions)
}
