# Sheets v4 support

This is a narrow Sheets surface for spreadsheet values and an org chart. It is covered by an official Google Go client round trip against the emulator; live Google parity has not been verified.

| Method | HTTP | Modeled behavior |
| --- | --- | --- |
| `spreadsheets.create` | `POST /v4/spreadsheets` | Create a named spreadsheet with default or supplied tabs. |
| `spreadsheets.get` | `GET /v4/spreadsheets/{id}` | Read spreadsheet properties, tabs, and charts. |
| `spreadsheets.values.update` | `PUT /v4/spreadsheets/{id}/values/{range}` | Write `RAW` values to a sheet-qualified A1 range or expand from a single-cell anchor. |
| `spreadsheets.values.get` | `GET /v4/spreadsheets/{id}/values/{range}` | Read ROWS/COLUMNS values with supported RAW formatted/unformatted rendering. |
| `spreadsheets.values.clear` | `POST /v4/spreadsheets/{id}/values/{range}:clear` | Clear values in a range. |
| `spreadsheets.batchUpdate` | `POST /v4/spreadsheets/{id}:batchUpdate` | Atomically add an org chart on a new object sheet; preserve supplied chart IDs and validate referenced ranges. |

Other batch requests and value input options return explicit errors. Formula evaluation, Drive ownership, permissions, and full Sheets formatting are not modeled. Spreadsheet state survives restart when SQLite mode is enabled.

A1 parsing supports quoted/escaped sheet titles, absolute references, unqualified ranges, and whole rows/columns. Updates expand a single-cell anchor, skip `null`, clear with `""`, and report updated row/column/cell counts. Responses support `includeValuesInResponse`; spreadsheet readback supports basic `includeGridData`. Grid dimensions and sheet IDs are preserved. Empty batches are valid; a rejected later request leaves no earlier request applied. Partial-response `fields` selectors are validated before mutation.

Valid but unimplemented fields/options (including `USER_ENTERED`, formulas, overlays, R1C1, and unsupported formatting/filtering) return `501`; malformed fields, input types, and enums return `400`. These explicit unsupported errors are emulator behavior, not Google failure parity. Delegated Sheets scope acquisition currently fails with `unauthorized_client`; ADC has insufficient token scope, so live success/error comparison remains unverified.
