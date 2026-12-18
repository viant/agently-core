# Completed response presentation

`PresentResponse` presents a completed public assistant response as text. It is a
pure function: no transport, credentials, model calls, storage or Slack API.
Supply the exact completed turn's canonical final, optional public standalone
messages selected by `sdk.SelectStandaloneAssistantMessages(turn)`, and a
caller-owned conversation URL. The link is first in every mode. Standalone
messages follow in canonical order, then the final answer/report. Execution
narration, internal messages and tool results are excluded by native ownership,
without matching headings such as "Key findings" or comparing message contents.
The source conversation and browser report remain unchanged.

Native selection retains repeated message IDs. Only this Slack presenter removes
repetitions: the first standalone occurrence with a nonempty ID is presented.
Messages without IDs remain separate, and the final is always independent.
Message contents are not compared for deduplication. Neither selection nor
presentation mutates the source messages.

```go
result, err := slack.PresentResponse(slack.ResponseInput{
    Content:            finalContent,
    StandaloneMessages: sdk.SelectStandaloneAssistantMessages(turn),
    ConversationURL:    "https://example.org/app/conversation/example",
    DisplayName:        "Example assistant",
    Mode:               slack.ResponseSummary,
})
```

`DisplayName` is optional plain text. A missing or whitespace-only name uses
`View full response` as the conversation link label; a supplied name uses
`View full response in Example assistant`. Surrounding whitespace is trimmed,
and Markdown syntax in the name is escaped. The caller owns the URL; a name
alone never creates a link.

| Mode | Output |
| --- | --- |
| `raw` (also the zero value) | Unchanged message bodies, including Forge fences |
| `cli_compatible` | Native prose projection, `[Interactive content]`, frozen CLI-style committed summaries, `[report]` headings |
| `summary` | The same summary extraction with readable headings without technical markers |
| `normalized_summary` | Prose and first nonempty authored `markdownBlock.markdown` in each final native committed report |
| `report_text` | Prose, authored text fields, static tables, single-record KPIs and status badges from final `report-document-v1` reports |

All modes put the conversation link first when the caller supplies a URL.

The CLI-compatible baseline uses matching raw scope/ID `start` and `commit`,
the first nonempty exact `markdownBlock`, and commit order. It ignores
append/patch/replace. This small, frozen extractor is independent of the CLI;
changing either presentation does not change the other. It omits CLI
infrastructure output and earlier stream narration. Each standalone message and
the final are processed independently; report transactions never cross messages.

Native modes reuse `sdk.NormalizeRenderedContent`, including transaction
assembly, accepted patches/removals, replace and implicit commit. Summary modes
can produce identical output when the selected summary has not changed.
`normalized_summary` reflects accepted updates; `summary` retains its frozen
start/commit extraction. Summary modes limit each summary to 8192 Unicode runes
with an explicit truncation notice.
`report_text` has no additional global truncation limit. It reads document
title/subtitle/description and text from markdown, info panels, callouts,
sections, composites and tab groups in the native flat block order. References
are not followed again. All authored sections are included; browser visibility
is not emulated. Static tables become Markdown tables in declared column and row
order. Their cells use Forge's native source/display key resolution. Single-record
KPIs become a bold label and value, with an optional suffix and same-row secondary
value. Declared formats use Forge's opt-in `fenced.FormatTextValue`; unformatted
scalar text and number tokens retain their spelling, including long identifiers. Null and
missing cell values appear as an em dash. Empty tables show `No data.`

Numeric formats supported by this projection are `currency`, `currency2`,
`percent`, `percentFraction`, `percentFraction2`, `integer`, `compact`,
`compactNumber`, `number`, `number0`, `number1`, `number2` and `number5`.
`number` and `number5` group thousands with commas and keep their existing maximum
of three and five fractional digits. `number0` has no fractional digits,
`number1` has exactly one, and `number2` has up to two. `currency2` uses USD and
exactly two fractional digits; `percentFraction2` multiplies a fraction by 100
and appends `%` with exactly two fractional digits. For example, `0.125` becomes
`12.50%`, and `901214` with `number` becomes `901,214`.

Literal formats are empty, `text`, `id`, `raw` and `plain`. Their values retain
their spelling without grouping. Forge owns the supported-format decision;
unrecognized formats omit the whole element instead of using a generic fallback.
Other Forge callers continue to use their existing formatter unless they
explicitly choose the text-formatting API.

Only JSON arrays of records from the native assembly's bound static datasets are
read. Dataset transactions and ownership stay with the native normalizer. This
presenter performs no fetches, calculations or expression evaluation. Multi-record
KPIs, conditional/cross-dataset secondary values, mapped display dictionaries,
CSV inputs and nonscalar cells are outside this initial conversion capability.
KPI body templates or presentation modes other than the default/card, and table
pivot, hierarchy or summary-row declarations, also omit the whole element.
Charts and other report grammars remain omitted. Table data and labels are literal
Markdown text: pipes are escaped and embedded line breaks become spaces.

Each table or KPI is converted atomically. If an element cannot be represented,
its entire output, including its heading and any preceding rows, is omitted.
Other supported elements and prose remain in order. Existing limitation notices
are aggregated once; a fully supported report does not get a notice merely for
carrying its bound dataset. The canonical source and datasets are never mutated.

Non-raw modes use the native complete-text projector to hide recognized rich
payloads, including malformed/open fences; they never fall back to raw JSON.
With a conversation URL, intentional omissions produce `Additional interactive
content is available in the full response.` Unsupported or incomplete content
produces `Some content could not be presented here. View the full response.`
A supplied display name replaces the destination with that application name.
Without a URL, notices only describe content that could not be presented in
Slack, optionally naming its source; they do not advertise another interface.
Notices are aggregated once
across messages, with incomplete presentation taking precedence, while retaining
available prose and summaries. Ordinary code/JSON fences and
literal placeholder text follow the existing native projection. A missing URL
omits the link; an empty answer with a URL still starts with the link. An unknown
mode returns an error; expected presentation
limitations return fixed diagnostic codes without payloads.

The caller owns Markdown delivery, chunking, retries, URL construction and access
control. Present once before persisting an outbox; retry those exact stored parts.

### Static status badges

`report_text` renders `badgesBlock` as an optional heading and an ordered bullet
list of labels and resolved display values. Forge's existing badge normalization
owns literal values, first-record `valueField` lookup, explicit `displayValue`,
formatting and matching rules. The presenter escapes the resolved text; it does
not render badge colors or infer status meanings. Literal badges need no dataset.
Declared datasets must resolve to the same report's static JSON records, as for
tables and KPIs. Missing scalar values follow native Forge formatting.

`displayKey`, `displayValueMap` and `labelMode=field` are outside this projection.
An unsupported item omits the whole badge block through the existing aggregate
limitation notice. Other supported report blocks remain in order. The source,
web presentation and other response modes are unchanged.
