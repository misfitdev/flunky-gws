# Sheets v4 support

This is a narrow Sheets surface for spreadsheet values and an org chart. It is covered by an official Google Go client round trip against the emulator; live Google parity has not been verified.

| Method | HTTP | Modeled behavior |
| --- | --- | --- |
| `spreadsheets.create` | `POST /v4/spreadsheets` | Create a named spreadsheet with default or supplied tabs. |
| `spreadsheets.get` | `GET /v4/spreadsheets/{id}` | Read spreadsheet properties, tabs, and charts. |
| `spreadsheets.values.update` | `PUT /v4/spreadsheets/{id}/values/{range}` | Write `RAW` values to a sheet-qualified A1 range or expand from a single-cell anchor. |
| `spreadsheets.values.get` | `GET /v4/spreadsheets/{id}/values/{range}` | Read ROWS/COLUMNS values with supported RAW formatted/unformatted rendering. |
| `spreadsheets.values.clear` | `POST /v4/spreadsheets/{id}/values/{range}:clear` | Clear values in a range. |
| `spreadsheets.batchUpdate` | `POST /v4/spreadsheets/{id}:batchUpdate` | Atomically add an org chart on a new object sheet with single-row or single-column sources. Preserve supplied chart IDs and require a common orientation within each source list. |

Other batch requests and value input options return explicit errors. Formula evaluation, Drive ownership, permissions, and full Sheets formatting are not modeled. Spreadsheet state survives restart when SQLite mode is enabled.

Creation reserves explicit sheet IDs before assigning IDs to sheets that omit them. Batch updates accept an empty `responseRanges` array. Selecting specific ranges for the batch response returns `501`.

A1 parsing supports quoted/escaped sheet titles, absolute references, unqualified ranges, and whole rows/columns. Updates expand a single-cell anchor, skip `null`, clear with `""`, and report updated row/column/cell counts. Responses support `includeValuesInResponse`; spreadsheet readback supports basic `includeGridData`. Grid dimensions and sheet IDs are preserved. Empty batches are valid; a rejected later request leaves no earlier request applied. Partial-response `fields` selectors are validated before mutation.

The emulator returns `updatedData` in row order, including for column-major input. Live Google behavior for that response orientation and for the exact `updatedRange` bounds of sparse or all-`null` writes remains unverified. Google's selective-write example skips cells but omits `updatedData` and lists different request and response bounds. [Google Sheets writing samples](https://developers.google.com/workspace/sheets/api/samples/writing#selective-range)

Full-sheet grid readback preserves the row positions in a single `GridData` block per tab. A distant populated row still increases response size because preceding empty rows occupy positions in `rowData`, at about 14 bytes per row. Grid data ends at the last row holding a value and each row at its last value, so clearing distant values shrinks it again. The limit counts rows through the last nonempty row plus cells through each row's last nonempty cell, including empty gaps before it. When that count across all tabs exceeds 1,000,000, `spreadsheets.get` with `includeGridData=true` and `batchUpdate` with `responseIncludeGridData=true` return `501` instead, and the batch is not applied; read values with `spreadsheets.values.get`. A `fields` mask that excludes `sheets.data` (or `updatedSpreadsheet.sheets.data`) skips grid data and the limit. Measured on an Apple M-series laptop, one cell at row 10,000,000 produced a 140 MB response that took 656 ms to build while other requests waited. The emulator validates each org-chart source range independently. Live behavior for mismatched label, parent-label, and tooltip lengths remains unverified. [Google Sheets Sheet resource](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets/sheets#Sheet)

A `values.update` body `range` that differs from the URL range returns `501`; a malformed one returns `400`. Valid but unimplemented fields/options (including `USER_ENTERED`, formulas, overlays, R1C1, and unsupported formatting/filtering) return `501`; malformed fields, input types, and enums return `400`. Responses are JSON only: `alt=media` and `alt=proto` return `501` and other `alt` values return `400` before any mutation. These explicit unsupported errors are emulator behavior, not Google failure parity. Delegated Sheets scope acquisition currently fails with `unauthorized_client`; ADC has insufficient token scope, so live success/error comparison remains unverified.
