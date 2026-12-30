package tui

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"topsailai_agent_cluster/internal/protocol"
)

// EndpointFailure identifies an endpoint whose inventory could not be observed.
type EndpointFailure struct {
	EndpointID string
	Err        error
}

// TableOptions controls table presentation without changing query semantics.
type TableOptions struct {
	// Width bounds terminal columns; zero preserves the full table.
	Width int
	// Full disables every truncation: the width bound and the per-column caps.
	// A narrow terminal then wraps instead of losing data.
	Full bool
	// Grow lets a growable column spend the width the table does not need, so a
	// value is printed in full when the terminal has room for it. It is set only
	// by a real terminal boundary: a redirected stream and an unknown width keep
	// the capped layout, because their width is not a budget that can be spent.
	Grow  bool
	Color ColorPolicy
	Clean bool
	// All includes endpoints that are not online. The default omits them, because
	// an offline endpoint cannot report: querying it produces a failure that
	// describes the endpoint's own state rather than a defect, and a row built
	// from that failure reads as a session observation it never made. Clean stays
	// a separate decision, because it also hides an online endpoint whose fetch
	// failed, which the default still shows.
	All    bool
	OnRows func([]SessionRow)
	// Location formats the DATA_STATUS success stamp; nil means the local timezone.
	Location *time.Location
	// HideSessionID drops the SESSION_ID column from the rendered layout. It is an
	// interactive presentation choice only: the provider session ID stays on the
	// row, so it is still accepted as a command target, but it is not printed.
	HideSessionID bool
	// Brief renders the narrow column set: the fields that identify a row (NO and
	// SESSION_NAME) plus MESSAGES and LLM. It is a column-set choice, independent
	// of Full, which is a truncation choice, so "brief and untruncated" is a
	// coherent request.
	//
	// ShowModel and ShowEndpoint add the MODEL and ENDPOINT columns back to a
	// brief table. They are opt-in because both columns are descriptive rather
	// than identifying, and a brief table exists to fit a narrow terminal; a
	// caller that wants either one asks for it explicitly.
	Brief        bool
	ShowModel    bool
	ShowEndpoint bool
}

// Column keys name one logical field so a layout change cannot silently shift
// colours, alignment, or the DATA_STATUS warning.
const (
	columnNo         = "no"
	columnState      = "state"
	columnMessages   = "messages"
	columnLLM        = "llm"
	columnModel      = "model"
	columnCTS        = "cts"
	columnName       = "name"
	columnID         = "id"
	columnWorkspace  = "workspace"
	columnEndpoint   = "endpoint"
	columnDataStatus = "data_status"
)

// workspaceColumnCap bounds the PROJECT_WORKSPACE column. A workspace path is
// descriptive context, not a selector, so it must not push the fleet table past
// the terminal: 23 display cells keep the identifying tail of a path visible
// while leaving room for the columns that address a row. Both the session and
// the history layouts read this one constant, because two copies of the number
// would drift apart on the next change.
//
// The cap is a default, not a ceiling. A terminal with width to spare grows the
// column back towards the complete path (see growColumns), so a wide screen shows
// the whole value while a narrow one still keeps the identifying tail.
const workspaceColumnCap = 23

// modelColumnCap bounds the MODEL column. A model name is a descriptive fact
// about the row rather than a selector, so it must not push the fleet table past
// the terminal: 24 display cells keep an ordinary provider model identifier
// visible while leaving room for the columns that address a row.
const modelColumnCap = 24

// ctsColumnCap bounds the CTS column, which shows the current turn runtime. A
// duration is short by construction, so the cap only has to hold the longest
// whole-second value the protocol accepts.
const ctsColumnCap = 12

// tableColumn describes one column: its header, its width cap, whether it is
// never truncated, whether it keeps its own warning colour, whether it may spend
// spare width, and which end a clipped value keeps.
type tableColumn struct {
	key    string
	header string
	cap    int
	wide   bool
	warn   bool
	// grow marks a column that may widen past its cap into width the table does
	// not need. Only a descriptive column is marked: a selector column must keep
	// a predictable width so the columns that address a row stay aligned.
	grow bool
	// leftClip keeps the tail of an over-wide value instead of its head. A path
	// shares a long prefix with its siblings, so its tail identifies it.
	leftClip bool
}

// allColumns is the complete column set. SESSION_STATUS is dropped when the row
// colour already carries the state, because the column would only repeat it.
var allColumns = []tableColumn{
	{key: columnNo, header: "NO", cap: 4},
	{key: columnState, header: "SESSION_STATUS", cap: 14},
	{key: columnName, header: "SESSION_NAME", cap: 64, wide: true},
	{key: columnID, header: "SESSION_ID", cap: 36},
	{key: columnMessages, header: "MSG", cap: 13},
	{key: columnLLM, header: "LLM", cap: 54},
	{key: columnModel, header: "MODEL", cap: modelColumnCap},
	{key: columnCTS, header: "CTS", cap: ctsColumnCap},
	{key: columnWorkspace, header: "PROJECT_WORKSPACE", cap: workspaceColumnCap, grow: true, leftClip: true},
	{key: columnEndpoint, header: "ENDPOINT", cap: 20},
	{key: columnDataStatus, header: "DATA_STATUS", cap: 35, warn: true},
}

// columnsFor returns the columns to render for one output capability. Colour
// already shows the state on every cell of the row, so SESSION_STATUS is omitted
// there; without colour it stays, because it is then the only per-row state
// signal.
func columnsFor(policy ColorPolicy) []tableColumn {
	if !policy.Enabled {
		return allColumns
	}
	columns := make([]tableColumn, 0, len(allColumns)-1)
	for _, column := range allColumns {
		if column.key == columnState {
			continue
		}
		columns = append(columns, column)
	}
	return columns
}

// briefColumnKeys is the column set a brief layout prints: the fields that
// identify a row plus MESSAGES, LLM and CTS. It is a set rather than a list of removals, so a
// column added later is absent from a brief table by default instead of silently
// widening it.
//
// MESSAGES, LLM and CTS are included because they are runtime facts an operator
// scans while choosing a session, and all three are carried by persisted inventory,
// so printing them costs no provider read. The columns that stay out are the
// ones that either duplicate the row colour (SESSION_STATUS), widen the table
// with an opaque value (SESSION_ID), describe the row rather than identify it
// (PROJECT_WORKSPACE, DATA_STATUS), or are descriptive facts a caller asks for
// explicitly (MODEL, ENDPOINT). MODEL and ENDPOINT are opt-in through
// ShowModel and ShowEndpoint, so a brief table stays narrow by default.
var briefColumnKeys = map[string]bool{
	columnNo:       true,
	columnName:     true,
	columnMessages: true,
	columnLLM:      true,
	columnCTS:      true,
}

// briefColumnKept reports whether one column survives the brief column set.
// MODEL and ENDPOINT are the two opt-in columns: they are absent by default and
// return only when the caller asked for them, so the default brief table stays
// narrow while an operator who needs the fact can still see it.
func briefColumnKept(options TableOptions, key string) bool {
	if briefColumnKeys[key] {
		return true
	}
	if key == columnModel && options.ShowModel {
		return true
	}
	if key == columnEndpoint && options.ShowEndpoint {
		return true
	}
	return false
}

// layoutColumns returns the columns one render actually prints. It starts from
// the colour-dependent layout and then applies the presentation choices that do
// not depend on colour, so a hidden column is dropped for every colour policy.
//
// Brief is applied last and is a set, so it wins over the colour layout: a brief
// table prints the same columns whether or not colour is enabled, which is what
// makes the layout predictable for an operator who redirected the output.
func layoutColumns(options TableOptions) []tableColumn {
	columns := columnsFor(options.Color)
	kept := make([]tableColumn, 0, len(columns))
	for _, column := range columns {
		if options.HideSessionID && column.key == columnID {
			continue
		}
		if options.Brief && !briefColumnKept(options, column.key) {
			continue
		}
		kept = append(kept, column)
	}
	return kept
}

// layoutPrintsColumn reports whether one render actually prints a column.
//
// It asks the layout rather than the flags, because a flag is an input and the
// layout is the decision. A caller that skips work for a column the layout drops
// therefore stays correct when a new flag or a new column set changes what is
// printed, instead of encoding the current flag combination a second time.
func layoutPrintsColumn(options TableOptions, key string) bool {
	for _, column := range layoutColumns(options) {
		if column.key == key {
			return true
		}
	}
	return false
}

// layoutHeaders lists the headers of one rendered layout, so a caller that needs
// the printed headers never has to rebuild the layout itself.
func layoutHeaders(options TableOptions) []string {
	return columnHeaders(layoutColumns(options))
}

// columnHeaders returns the header text of one layout.
func columnHeaders(columns []tableColumn) []string {
	headers := make([]string, len(columns))
	for i, column := range columns {
		headers[i] = column.header
	}
	return headers
}

// columnWidths starts every column at its header width, so a short value never
// widens the table beyond its content.
func columnWidths(columns []tableColumn) []int {
	widths := make([]int, len(columns))
	for i, column := range columns {
		widths[i] = displayWidth(column.header)
	}
	return widths
}

// measureColumns derives every column width from the header and the rendered
// cells. A full layout ignores the per-column caps, so a long value is never
// shortened; a bounded layout keeps the cap that stops one field from consuming
// the whole terminal.
func measureColumns(cells [][]string, columns []tableColumn, full bool) []int {
	widths := columnWidths(columns)
	for _, row := range cells {
		for j, cell := range row {
			n := displayWidth(cell)
			if n <= widths[j] {
				continue
			}
			if full || columns[j].wide {
				// A full layout and a wide column keep the complete value.
				widths[j] = n
				continue
			}
			widths[j] = minInt(n, columns[j].cap)
		}
	}
	return widths
}

// writeTable renders one measured table. A full layout never applies the
// terminal bound, so a narrow terminal wraps the complete values instead of
// clipping them; a bounded layout keeps the existing fitting and narrow rules.
//
// Growth runs before fitting, so the shrinker stays the final safety net: a
// column can only spend width the table does not need, and a table that still
// does not fit is reduced exactly as before.
func writeTable(out io.Writer, headers []string, cells, states [][]string, rowStyles []string, widths []int, columns []tableColumn, options TableOptions) error {
	if options.Full {
		return writeFramedTable(out, headers, cells, states, rowStyles, widths, columns, options.Color)
	}
	if options.Grow {
		growColumns(widths, cells, columns, options.Width)
	}
	fitTableWidths(widths, options.Width)
	if options.Width > 0 && options.Width < minimumTableWidth(len(widths)) {
		return writeNarrowTable(out, cells, states, rowStyles, columns, options.Width, options.Color)
	}
	return writeFramedTable(out, headers, cells, states, rowStyles, widths, columns, options.Color)
}

// growColumns spends the width a table does not need on the columns that may
// grow, so a value is printed in full when the terminal has room for it.
//
// The spare width is what the terminal offers beyond the measured table, so a
// table that already fills the terminal grows nothing and keeps its capped
// layout. Columns are visited in layout order and each takes only what it needs
// to reach its natural width, so the result never depends on which column
// happens to be widest. A zero limit means the width is unknown, which is not a
// budget that can be spent, so nothing grows.
func growColumns(widths []int, cells [][]string, columns []tableColumn, limit int) {
	if limit <= 0 {
		return
	}
	spare := limit - tableWidth(widths)
	if spare <= 0 {
		return
	}
	for j, column := range columns {
		if spare <= 0 {
			return
		}
		if !column.grow {
			continue
		}
		natural := naturalColumnWidth(cells, j, widths[j])
		if natural <= widths[j] {
			continue
		}
		add := minInt(natural-widths[j], spare)
		widths[j] += add
		spare -= add
	}
}

// naturalColumnWidth reports the widest rendered value of one column, so a
// growable column can be widened to exactly the width its content needs.
func naturalColumnWidth(cells [][]string, index, current int) int {
	natural := current
	for _, row := range cells {
		if index >= len(row) {
			continue
		}
		if n := displayWidth(row[index]); n > natural {
			natural = n
		}
	}
	return natural
}

// tableWidth reports the rendered width of one measured table, including the
// separators between columns.
func tableWidth(widths []int) int {
	if len(widths) == 0 {
		return 0
	}
	total := 3 * (len(widths) - 1)
	for _, width := range widths {
		total += width
	}
	return total
}

// tableHeaders lists the plain layout headers, used by callers that render
// without colour such as help and redirected output.
var tableHeaders = columnHeaders(allColumns)

// minimumTableWidth reports the smallest width able to hold one column per field.
func minimumTableWidth(columns int) int {
	return 3*(columns-1) + columns
}

// RenderTable writes a bounded table and sorted endpoint diagnostics.
func RenderTable(out, errors io.Writer, rows []SessionRow, failures []EndpointFailure, options TableOptions) error {
	assignRowNumbers(rows)
	columns := layoutColumns(options)
	headers := columnHeaders(columns)
	cells := make([][]string, len(rows))
	states := make([][]string, len(rows))
	rowStyles := make([]string, len(rows))
	for i, row := range rows {
		cells[i] = projectCells(tableCells(row, options.Location), columns)
		states[i] = tableStates(row, columns)
		rowStyles[i] = stateStyle(rowState(row))
	}
	widths := measureColumns(cells, columns, options.Full)
	if err := writeTable(out, headers, cells, states, rowStyles, widths, columns, options); err != nil {
		return err
	}
	if len(rows) > 0 {
		if err := writeStatusSummary(out, rows, options.Color); err != nil {
			return err
		}
		if layoutPrintsColumn(options, columnLLM) {
			if err := writeLLMSummary(out, rows, options.Color); err != nil {
				return err
			}
		}
	}
	if len(rows) == 0 {
		if len(failures) == 0 {
			if _, err := io.WriteString(out, "no sessions\n"); err != nil {
				return err
			}
		} else if _, err := io.WriteString(out, "no sessions available; partial failure\n"); err != nil {
			return err
		}
	}
	sort.Slice(failures, func(i, j int) bool { return failures[i].EndpointID < failures[j].EndpointID })
	for _, failure := range failures {
		if _, err := fmt.Fprintf(errors, "endpoint %s unavailable: %s\n", escapeCell(failure.EndpointID), sanitizeTerminal([]byte(failure.Err.Error()))); err != nil {
			return err
		}
	}
	return nil
}

// writeFramedTable draws one full-width table: a rule, the header row, a column
// separator, every data row, and a closing rule. It is shared by the session and
// endpoint layouts so both keep identical framing, clipping and colour rules.
func writeFramedTable(out io.Writer, headers []string, cells, states [][]string, rowStyles []string, widths []int, columns []tableColumn, policy ColorPolicy) error {
	writeRow := func(values, rowStates []string, rowStyle string, header bool) error {
		for i, value := range values {
			if i > 0 {
				if err := writeStyled(out, rowStyle, " │ ", policy); err != nil {
					return err
				}
			}
			cell := clipCell(value, widths[i])
			if !header && columns[i].leftClip {
				cell = clipCellLeft(value, widths[i])
			}
			cell += strings.Repeat(" ", widths[i]-displayWidth(cell))
			if header {
				if err := writeStyled(out, ansiBoldCyan, cell, policy); err != nil {
					return err
				}
				continue
			}
			state := ""
			if len(rowStates) > i {
				state = rowStates[i]
			}
			if err := writeTableCell(out, cell, columns[i], state, rowStyle, policy); err != nil {
				return err
			}
		}
		_, err := io.WriteString(out, "\n")
		return err
	}
	writeSeparator := func() error {
		for i, width := range widths {
			if i > 0 {
				if _, err := io.WriteString(out, "─┼─"); err != nil {
					return err
				}
			}
			if _, err := io.WriteString(out, strings.Repeat("─", width)); err != nil {
				return err
			}
		}
		_, err := io.WriteString(out, "\n")
		return err
	}
	// writeRule draws the full-width horizontal rule that frames the table.
	writeRule := func() error {
		total := 3 * (len(widths) - 1)
		for _, width := range widths {
			total += width
		}
		_, err := io.WriteString(out, strings.Repeat("─", total)+"\n")
		return err
	}
	if err := writeRule(); err != nil {
		return err
	}
	if err := writeRow(headers, nil, "", true); err != nil {
		return err
	}
	if err := writeSeparator(); err != nil {
		return err
	}
	for index, row := range cells {
		if err := writeRow(row, states[index], rowStyles[index], false); err != nil {
			return err
		}
	}
	return writeRule()
}

// statusOrder fixes the summary precedence so output is deterministic.
var statusOrder = []string{"running", "waiting_input", "idle", "ready", "stopped", "completed", "failed", "error", "offline", "unknown"}

// statusCount pairs one observed SESSION_STATUS with its row count.
type statusCount struct {
	State string
	Count int
}

// statusCounts tallies rows by state in a deterministic order.
func statusCounts(rows []SessionRow) []statusCount {
	tally := make(map[string]int, len(rows))
	for _, row := range rows {
		state := row.State
		if state == "" {
			state = "unknown"
		}
		tally[state]++
	}
	counts := make([]statusCount, 0, len(tally))
	seen := make(map[string]bool, len(tally))
	for _, state := range statusOrder {
		if count, ok := tally[state]; ok {
			counts = append(counts, statusCount{State: state, Count: count})
			seen[state] = true
		}
	}
	// Unrecognized states stay visible, sorted so the summary never reorders.
	rest := make([]string, 0, len(tally))
	for state := range tally {
		if !seen[state] {
			rest = append(rest, state)
		}
	}
	sort.Strings(rest)
	for _, state := range rest {
		counts = append(counts, statusCount{State: state, Count: tally[state]})
	}
	return counts
}

// writeStatusSummary renders "running(3) | input(2)" below the table, colouring
// each state with the same mapping the SESSION_STATUS column uses.
//
// A session whose liveness the provider could not verify is reported as
// unknown, so it lands in the unknown bucket like any other unknown state. The
// summary deliberately does not name that subset: the line reports one
// dimension, the reported state, and a second label on the same line made the
// numbers ambiguous about which dimension each one counted. The per-row
// distinction stays visible in the table, in the info detail and in the refusal
// message, so dropping the label here hides nothing.
func writeStatusSummary(out io.Writer, rows []SessionRow, policy ColorPolicy) error {
	counts := statusCounts(rows)
	if len(counts) == 0 {
		return nil
	}
	for i, count := range counts {
		if i > 0 {
			if err := writeStyled(out, ansiDim, " | ", policy); err != nil {
				return err
			}
		}
		label := statusSummaryLabel(count.State) + "(" + strconv.Itoa(count.Count) + ")"
		if err := writeStyled(out, stateStyle(count.State), label, policy); err != nil {
			return err
		}
	}
	_, err := io.WriteString(out, "\n")
	return err
}

// llmSummary aggregates the LLM column below the table over the running
// sessions only: a session that is not running is not issuing model requests,
// so its last measured value would describe a process that is no longer live.
// The request rate is summed because rates are additive. The p95 values feed an
// arithmetic mean, with the maximum and minimum reported beside it so the spread
// of the individual sessions stays visible. A p95 is a per-process quantile, so
// this mean is not a quantile of the merged samples; the avg label keeps that
// reading honest. A component measured by no running row is omitted rather than
// rendered as zero, because zero is a measurement nobody made.
type llmSummary struct {
	rateSum  int
	rateRows int
	p95SumMS int64
	p95Rows  int
	p95MaxMS int64
	p95MinMS int64
}

// summarizeLLM aggregates the measured rate and p95 of every running row. Each
// running row is counted once, so a member row that shares its parent process is
// its own row in the table and therefore contributes its own measurement. A row
// whose liveness was not verified is not running, so it never contributes.
func summarizeLLM(rows []SessionRow) llmSummary {
	summary := llmSummary{}
	for _, row := range rows {
		if rowState(row) != protocol.SessionStateRunning || row.LLMActivity == nil {
			continue
		}
		if row.LLMActivity.RequestsPerMinute != nil {
			summary.rateSum += *row.LLMActivity.RequestsPerMinute
			summary.rateRows++
		}
		if row.LLMActivity.RequestP95MS != nil {
			value := *row.LLMActivity.RequestP95MS
			if summary.p95Rows == 0 || value > summary.p95MaxMS {
				summary.p95MaxMS = value
			}
			if summary.p95Rows == 0 || value < summary.p95MinMS {
				summary.p95MinMS = value
			}
			summary.p95SumMS += value
			summary.p95Rows++
		}
	}
	return summary
}

// llmSummaryText renders the summary components in one plain string, or "" when
// no running row measured either component.
func llmSummaryText(summary llmSummary) string {
	parts := make([]string, 0, 4)
	if summary.rateRows > 0 {
		parts = append(parts, "rpm="+strconv.Itoa(summary.rateSum))
	}
	if summary.p95Rows > 0 {
		average := float64(summary.p95SumMS) / float64(summary.p95Rows) / 1000
		parts = append(parts,
			"p95avg="+formatSeconds(average),
			"p95max="+formatP95Seconds(summary.p95MaxMS),
			"p95min="+formatP95Seconds(summary.p95MinMS))
	}
	if len(parts) == 0 {
		return ""
	}
	return "LLM(" + strings.Join(parts, ",") + ")"
}

// writeLLMSummary writes the aggregated LLM line below the table, in the same
// dim style as the status summary, so the two summary lines read as one block.
func writeLLMSummary(out io.Writer, rows []SessionRow, policy ColorPolicy) error {
	text := llmSummaryText(summarizeLLM(rows))
	if text == "" {
		return nil
	}
	if err := writeStyled(out, ansiDim, text, policy); err != nil {
		return err
	}
	_, err := io.WriteString(out, "\n")
	return err
}

// statusSummaryLabel shortens waiting_input to the operator-facing "input".
func statusSummaryLabel(state string) string {
	if state == "waiting_input" {
		return "input"
	}
	return state
}

// stateStyle is the single state-to-colour mapping shared by the table and the
// summary row, so a state can never be coloured differently in the two places.
//
// "unverified" is not a session state: it is the colour key rowState returns for
// a session whose liveness the provider could not verify, whose reported state is
// already the standard "unknown". It shares the dim colour with "unknown" and
// "idle", so the row itself does not distinguish them; the summary subset label
// and the refusal message carry that difference instead.
//
// stateNoSessions is not a session state either: it is the placeholder row for an
// Endpoint that reported an empty inventory. It is dim rather than yellow because
// yellow means "uncertain, needs a look", while an empty inventory is a definite
// answer. Colouring it yellow made a healthy Endpoint with nothing to show read as
// a condition the operator had to investigate, which is the opposite of what the
// row means. It stays outside the state vocabulary, so the SESSION_STATUS cell and
// the summary line still print the placeholder text and never a state name.
func stateStyle(state string) string {
	switch state {
	case "running":
		return ansiGreen
	case "stopped", "completed", "idle", "unknown", "unverified", stateNoSessions:
		return ansiDim
	case "failed", "error", "offline":
		return ansiRed
	default:
		return ansiYellow
	}
}

// tableCells returns every column value keyed by column key, so a layout can
// select a subset without depending on positional indices.
func tableCells(row SessionRow, location *time.Location) map[string]string {
	endpoint := row.EndpointLabel
	if endpoint == "" {
		endpoint = row.EndpointID
	}
	return map[string]string{
		columnNo:         strconv.Itoa(row.No),
		columnState:      escapeCell(row.State),
		columnMessages:   escapeCell(messagesCell(row)),
		columnLLM:        escapeCell(llmActivityCell(row)),
		columnModel:      escapeCell(sessionModelCell(row)),
		columnCTS:        escapeCell(sessionCTSCell(row)),
		columnName:       escapeCell(sessionTableDisplayName(row)),
		columnID:         escapeCell(row.ProviderSessionID),
		columnWorkspace:  escapeCell(row.ProviderProjectWorkspace),
		columnEndpoint:   escapeCell(endpoint),
		columnDataStatus: escapeCell(dataStatusCell(row, location)),
	}
}

// providerSessionDisplayName decorates a provider name only when the provider
// supplied a qualifier. The qualifier is presentation evidence, not an identity.
func providerSessionDisplayName(name, qualifier string) string {
	if qualifier == "" {
		return name
	}
	return "[" + qualifier + "]" + name
}

// driveNameMarker marks a verified running controller without dedicating a
// separate table column to controller detail. The trailing space separates the
// marker from both a provider qualifier and an unqualified session name.
const driveNameMarker = "[drive] "

// sessionTableDisplayName decorates only the table projection. Session identity,
// selectors, JSON output, and persisted provider names remain unchanged.
func sessionTableDisplayName(row SessionRow) string {
	name := providerSessionDisplayName(row.ProviderDisplayName, row.ProviderSessionQualifier)
	if driveRunningVerified(row) {
		return driveNameMarker + name
	}
	return name
}

// projectCells orders the keyed values into one layout.
func projectCells(values map[string]string, columns []tableColumn) []string {
	cells := make([]string, len(columns))
	for i, column := range columns {
		cells[i] = values[column.key]
	}
	return cells
}

// tableStates derives each column's colour state from the row itself, so a
// decorated cell such as "ok (<timestamp>)" keeps the colour of its base status.
//
// The SESSION_NAME cell is the one exception: its drive marker is emphasised when
// the Provider verified a running controller. The row colour still reports the
// session state, because a controller is a separate fact.
func tableStates(row SessionRow, columns []tableColumn) []string {
	states := make([]string, len(columns))
	for i, column := range columns {
		if column.warn {
			states[i] = dataStatus(row)
			continue
		}
		if column.key == columnName && driveRunningVerified(row) {
			states[i] = stateDriveRunning
			continue
		}
		states[i] = rowState(row)
	}
	return states
}

// driveRunningVerified reports whether the provider verified a live controller.
// An unverified, stale, exited, failed, absent or unknown record is never
// emphasised, because emphasis must mean "a controller is running right now".
func driveRunningVerified(row SessionRow) bool {
	return row.Drive != nil && row.Drive.State == protocol.DriveStateRunning && row.Drive.Verified
}

// dataStatusCell embeds the latest success stamp in DATA_STATUS.
func dataStatusCell(row SessionRow, location *time.Location) string {
	base := dataStatus(row)
	stamp := formatLastSuccess(row.LastSuccessAtMS, location)
	if stamp == "-" {
		return base
	}
	return base + " (" + stamp + ")"
}

// formatLastSuccess renders the latest successful collection stamp as a clock
// time, or "-" when no collection has succeeded yet.
//
// The layout comes from formatClockTime, so this cell and the endpoint table
// cannot disagree about how a table cell renders a time.
func formatLastSuccess(value *int64, location *time.Location) string {
	return formatClockTime(optionalTimeValue(value), location)
}
func escapeCell(value string) string {
	clean := sanitizeTerminal([]byte(value))
	clean = strings.NewReplacer("\n", "�", "\r", "�", "\t", "�").Replace(clean)
	return strings.ReplaceAll(clean, "\\", "\\\\")
}
func clipCell(value string, width int) string {
	if displayWidth(value) <= width {
		return value
	}
	if width <= 3 {
		return strings.Repeat(".", width)
	}
	return value[:safeClipIndex(value, width-3)] + "..."
}
func safeClipIndex(value string, limit int) int {
	used := 0
	for i, r := range value {
		runeWidth := runeDisplayWidth(r)
		if used+runeWidth > limit {
			return i
		}
		used += runeWidth
	}
	return len(value)
}

// clipCellLeft keeps the tail of an over-wide value, so a path that shares a
// long prefix with its siblings still shows the part that identifies it.
func clipCellLeft(value string, width int) string {
	if displayWidth(value) <= width {
		return value
	}
	if width <= 3 {
		return strings.Repeat(".", width)
	}
	return "..." + value[safeClipStartIndex(value, width-3):]
}

// safeClipStartIndex returns the byte offset where the last limit display
// columns of value begin, so a left clip never splits a rune.
func safeClipStartIndex(value string, limit int) int {
	used := 0
	for i := len(value); i > 0; {
		r, size := utf8.DecodeLastRuneInString(value[:i])
		runeWidth := runeDisplayWidth(r)
		if used+runeWidth > limit {
			return i
		}
		used += runeWidth
		i -= size
	}
	return 0
}
func displayWidth(value string) int {
	width := 0
	for _, r := range value {
		width += runeDisplayWidth(r)
	}
	return width
}
func runeDisplayWidth(value rune) int {
	if value == 0 || value == utf8.RuneError || value == '\u200b' || value == '\u200c' || value == '\u200d' || value == '\u2060' {
		return 0
	}
	if value >= 0x300 && value <= 0x36f {
		return 0
	}
	if (value >= 0x1100 && value <= 0x115f) || (value >= 0x2329 && value <= 0x232a) ||
		(value >= 0x2e80 && value <= 0xa4cf) || (value >= 0xac00 && value <= 0xd7a3) ||
		(value >= 0xf900 && value <= 0xfaff) || (value >= 0xfe10 && value <= 0xfe19) ||
		(value >= 0xfe30 && value <= 0xfe6f) || (value >= 0xff00 && value <= 0xff60) ||
		(value >= 0xffe0 && value <= 0xffe6) || (value >= 0x1f300 && value <= 0x1faff) {
		return 2
	}
	return 1
}
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// rowState reports the colour key for one row. A session whose liveness the
// provider could not verify reports the standard "unknown" state, so returning
// row.State alone would colour it exactly like a provider-reported unknown
// session. The "unverified" key is a colour key only: the SESSION_STATUS cell
// still renders row.State, because the state vocabulary is a protocol contract
// and "unverified" is not a state.
func rowState(row SessionRow) string {
	if row.Unverified {
		return "unverified"
	}
	return row.State
}

// messagesCell renders the two message counts as one "inbound/outbound" value.
//
// The order is the cluster's own: inbound first, because it is the count the
// operator contributed, and outbound second, because it is what the agent spent
// on the model. A provider's own print order never decides this, because the
// column is a cluster surface and a second provider would print them differently.
//
// A nil observation renders as "-" rather than "0/0". The counts are a live
// measurement of a running session, so an unmeasured session has no counts at
// all, and printing zeroes would state a measurement nobody made. The two counts
// are printed together because either one alone is misleading: a session with
// many inbound and no outbound messages is waiting, while the reverse is not
// possible.
func messagesCell(row SessionRow) string {
	if row.Messages == nil {
		return "-"
	}
	return strconv.Itoa(row.Messages.Inbound) + "/" + strconv.Itoa(row.Messages.Outbound)
}

// sessionModelCell renders the bounded model name the provider resolved for this
// session. An absent name renders as "-" rather than an empty cell, because an
// empty cell in a table reads as a clipped value while the provider reports
// every row in the layout. The cluster never chooses a name itself: which source
// won is the provider's decision, and this cell only prints what arrived.
func sessionModelCell(row SessionRow) string {
	if row.ModelName == "" {
		return "-"
	}
	return row.ModelName
}

// sessionCTSCell renders the current turn runtime the provider reported for this
// session. An absent value renders as "-" rather than an empty cell or "0s",
// because no open turn is not a turn that just started. A measured value is
// printed in whole seconds through the shared duration formatter, so the column
// reads the same way as the LLM p95 duration beside it.
func sessionCTSCell(row SessionRow) string {
	if row.CurrentTurnMS == nil {
		return "-"
	}
	return formatSeconds(float64(*row.CurrentTurnMS) / 1000)
}

// llmActivityCell renders measured rate and latency first, then the fixed-order
// five-minute failure tuple when any of its measured values is non-zero. Missing
// failure values occupy their position as zero once the tuple is visible; when all
// measured values are zero, the tuple is omitted. This function returns plain text
// so measurement, clipping and non-terminal output never process ANSI bytes.
func llmActivityCell(row SessionRow) string {
	if row.LLMActivity == nil {
		return "-"
	}
	activity := row.LLMActivity
	parts := make([]string, 0, 3)
	if activity.RequestsPerMinute != nil {
		parts = append(parts, strconv.Itoa(*activity.RequestsPerMinute)+"/m")
	}
	if activity.RequestP95MS != nil {
		parts = append(parts, formatP95Seconds(*activity.RequestP95MS))
	}
	failures := [3]int{}
	measuredFailures := false
	for index, value := range []*int{activity.RequestFailures5M, activity.ToolCallFailures5M, activity.ContentMistakes5M} {
		if value != nil {
			failures[index] = *value
			measuredFailures = measuredFailures || *value != 0
		}
	}
	if measuredFailures {
		parts = append(parts, fmt.Sprintf("ERR/5m:%d,%d,%d", failures[0], failures[1], failures[2]))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

// formatSeconds renders a duration in seconds as whole seconds with no decimal
// point. Only the display rounds: the measured millisecond value stays exact in
// the protocol and in the persisted inventory, so nothing downstream loses
// precision.
func formatSeconds(seconds float64) string {
	return strconv.FormatFloat(seconds, 'f', 0, 64) + "s"
}

// formatP95Seconds renders a millisecond duration as displayed whole seconds.
func formatP95Seconds(milliseconds int64) string {
	return formatSeconds(float64(milliseconds) / 1000)
}

// dataStatus combines collection outcome and data freshness for table display.
func dataStatus(row SessionRow) string {
	base := "unrecognized"
	switch row.CollectionStatus {
	case "succeeded":
		base = "ok"
	case "failed", "partial", "unknown":
		base = row.CollectionStatus
	}
	if row.Unknown && row.Stale {
		return base + "/unknown+stale"
	}
	if row.Unknown {
		return base + "/unknown"
	}
	if row.Stale {
		return base + "/stale"
	}
	return base
}

// stateDriveRunning is a per-cell emphasis marker, not a session state. It is
// deliberately outside the session state vocabulary so it can never be confused
// with, or counted as, a row state by the summary or the row colour.
const stateDriveRunning = "drive_running"

// stateModelCurrent is a per-cell emphasis marker for the model profile a session is
// using now. Like stateDriveRunning it lives outside every state vocabulary, so it
// can never be counted as a row state or change a row colour.
const stateModelCurrent = "model_current"

// writeCellState writes one cell with the row's colour. A data row is coloured
// as a whole from its session state, so every cell and separator of that row
// shares one style; a warning column keeps its own colour when it reports a
// collection problem, because that signal must stay visible on a healthy row.
//
// The drive emphasis marker overrides the row colour for only the marker text, so
// a verified running controller is visible without recolouring the session name.
// It is bold green so it stays distinguishable from a running session row.
//
// The model-current marker reuses that mechanism for the same reason: the current
// profile is a separate fact from the row's availability, so colouring the whole
// row for it would make the AVAILABLE cell contradict its own row.
// writeTableCell applies column-specific styling only after the plain cell has
// been clipped and padded. The complete LLM failure suffix is red; its prefix and
// padding retain the row style, so separators also resume the row colour.
func writeTableCell(w io.Writer, cell string, column tableColumn, state, rowStyle string, policy ColorPolicy) error {
	if column.key == columnName && state == stateDriveRunning && policy.Enabled {
		return writeDriveNameCell(w, cell, rowStyle, policy)
	}
	if column.key != columnLLM || !policy.Enabled {
		return writeCellState(w, cell, column.warn, state, rowStyle, policy)
	}
	marker := strings.LastIndex(cell, "ERR/5m:")
	if marker < 0 || !validLLMFailureSuffix(strings.TrimSpace(cell[marker:])) {
		return writeCellState(w, cell, column.warn, state, rowStyle, policy)
	}
	end := len(strings.TrimRight(cell, " "))
	if err := writeStyled(w, rowStyle, cell[:marker], policy); err != nil {
		return err
	}
	if err := writeStyled(w, ansiRed, cell[marker:end], policy); err != nil {
		return err
	}
	return writeStyled(w, rowStyle, cell[end:], policy)
}

// writeDriveNameCell emphasises only the marker. A severely fitted cell can clip
// inside the marker; that fragment stays emphasised so the active-controller signal
// remains visible instead of being mistaken for provider text.
func writeDriveNameCell(w io.Writer, cell, rowStyle string, policy ColorPolicy) error {
	marker := strings.TrimSuffix(driveNameMarker, " ")
	if !strings.HasPrefix(cell, marker) {
		return writeStyled(w, ansiBoldGreen, cell, policy)
	}
	if err := writeStyled(w, ansiBoldGreen, marker, policy); err != nil {
		return err
	}
	return writeStyled(w, rowStyle, cell[len(marker):], policy)
}

// validLLMFailureSuffix recognizes only the complete generated tuple, so a clipped
// suffix containing an ellipsis is never partially coloured as if it were complete.
func validLLMFailureSuffix(value string) bool {
	if !strings.HasPrefix(value, "ERR/5m:") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(value, "ERR/5m:"), ",")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if _, err := strconv.Atoi(part); err != nil {
			return false
		}
	}
	return true
}

func writeCellState(w io.Writer, cell string, warn bool, state, rowStyle string, policy ColorPolicy) error {
	if !policy.Enabled {
		_, err := io.WriteString(w, cell)
		return err
	}
	if state == stateModelCurrent {
		return writeStyled(w, ansiBoldGreen, cell, policy)
	}
	if warn {
		switch {
		case state == "ok":
			return writeStyled(w, rowStyle, cell, policy)
		case strings.HasPrefix(state, "failed"):
			return writeStyled(w, ansiRed, cell, policy)
		default:
			return writeStyled(w, ansiYellow, cell, policy)
		}
	}
	return writeStyled(w, rowStyle, cell, policy)
}

func assignRowNumbers(rows []SessionRow) {
	for index := range rows {
		rows[index].No = index + 1
	}
}
