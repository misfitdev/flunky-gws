# Manual equivalent of the Workspace E2E gate

The automated gate is `python3 scripts/e2e`. Its scenario lives in `cmd/workspace-e2e` and uses official Google Go clients. Both the automated and manual flows require only this repository, Docker Compose, and the pinned floci-gcp image. No downstream application, checkout, image, credentials, or acceptance result is required.

This guide performs the same operations with curl. Tools: Docker Compose, curl, jq, OpenSSL, and Python 3. Use disposable local state. The callback helper only receives and displays HTTP; it implements no application workflow.

## 1. Start the emulators and callback receiver

From the repository root. If a default port is occupied, set `FLOCI_GWS_MANUAL_PORT` or `FLOCI_GCP_MANUAL_PORT` to a free port first:

```sh
dc() { docker compose -p fgws-manual -f compose.joint.yaml -f compose.e2e.manual.yaml "$@"; }
dc up -d --build --wait --wait-timeout 90 floci-gws floci-gcp
export E2E_GWS=http://127.0.0.1:${FLOCI_GWS_MANUAL_PORT:-4590}
export E2E_GCP=http://127.0.0.1:${FLOCI_GCP_MANUAL_PORT:-4588}
curl --fail "$E2E_GWS/healthz"
E2E_WORK=$(mktemp -d)
(umask 077; openssl rand -hex 32 > "$E2E_WORK/callback-token")
printf 'Callback work directory: %s\n' "$E2E_WORK"
```

The manual override publishes the emulators on loopback. In a second terminal, set `E2E_WORK` to the directory printed above. Bind the callback receiver to an address Docker can reach. The example uses all IPv4 interfaces for portability. Use a private test network or bind to the specific Docker-reachable interface.

```sh
E2E_CALLBACK_TOKEN="$(cat "$E2E_WORK/callback-token")" \
  python3 scripts/e2e-callback --listen 0.0.0.0 --log "$E2E_WORK/notices.jsonl"
```

The receiver listens on port 8099 and serves notice history on loopback.
It keeps up to 16 MiB of history in the run directory across restarts. Reuse the same token and log on restart.

```sh
curl --fail http://127.0.0.1:8099/events | jq
```

## 2. Acquire the local bearer

Generate a disposable key and a signed service-account-shaped assertion. The token endpoint is a local stub; it does not verify Google delegation or Workspace scopes.

```sh
openssl genrsa -out "$E2E_WORK/key.pem" 2048
b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
E2E_HEADER=$(printf '%s' '{"alg":"RS256","typ":"JWT"}' | b64url)
E2E_NOW=$(date +%s)
E2E_CLAIMS=$(jq -nc --arg aud "$E2E_GCP/token" --argjson iat "$E2E_NOW" \
  '{iss:"e2e@e2e-project.iam.gserviceaccount.com",scope:"https://www.googleapis.com/auth/admin.directory.group",aud:$aud,iat:$iat,exp:($iat+3600)}' | b64url)
E2E_SIGNATURE=$(printf '%s' "$E2E_HEADER.$E2E_CLAIMS" | openssl dgst -sha256 -sign "$E2E_WORK/key.pem" | b64url)
E2E_TOKEN=$(curl --fail -sS "$E2E_GCP/token" \
  --data-urlencode grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer \
  --data-urlencode "assertion=$E2E_HEADER.$E2E_CLAIMS.$E2E_SIGNATURE" | jq -er .access_token)
gws() { curl --fail -sS -H "Authorization: Bearer $E2E_TOKEN" -H 'Content-Type: application/json' "$@"; }
```

Use that bearer for every subsequent API request. The automated client additionally observes outgoing headers and fails if the exchanged bearer is absent.

## 3. Register a Reports watch and create the group

```sh
jq -nc --arg token "$(cat "$E2E_WORK/callback-token")" \
  '{id:"e2e-channel",type:"web_hook",address:"http://host.docker.internal:8099/hook",token:$token,payload:true}' |
  gws -X POST "$E2E_GWS/admin/reports/v1/activity/users/all/applications/admin/watch?eventName=CREATE_GROUP" \
    --data-binary @- > "$E2E_WORK/channel.json"
gws -X POST "$E2E_GWS/admin/directory/v1/groups" \
  -d '{"email":"e2e-group@example.test","name":"E2E Group"}' > "$E2E_WORK/group.json"
E2E_GROUP=$(jq -er .id "$E2E_WORK/group.json")
curl --fail -sS http://127.0.0.1:8099/events | jq
```

Expect channel `e2e-channel`, a bodyless `sync` with message number `1`, then `CREATE_GROUP` number `2`. Its payload kind is `admin#reports#activity`; the event is `CREATE_GROUP` and its `GROUP_EMAIL` is `e2e-group@example.test`.

## 4. Create accounts, membership, settings, and security labels

```sh
for E2E_PERSON in source destination; do
  gws -X POST "$E2E_GWS/admin/directory/v1/users" \
    -d "{\"primaryEmail\":\"e2e-$E2E_PERSON@example.test\",\"password\":\"test-only-password\",\"name\":{\"givenName\":\"$E2E_PERSON\",\"familyName\":\"E2E\"}}" > "$E2E_WORK/$E2E_PERSON.json"
done
E2E_SRC=$(jq -er .id "$E2E_WORK/source.json")
E2E_DST=$(jq -er .id "$E2E_WORK/destination.json")
gws -X POST "$E2E_GWS/admin/directory/v1/groups/$E2E_GROUP/members" \
  -d '{"email":"e2e-destination@example.test","role":"MEMBER"}'
gws -X PATCH "$E2E_GWS/admin/directory/v1/groups/$E2E_GROUP/members/$E2E_DST" -d '{"role":"MANAGER"}'
gws -X PUT "$E2E_GWS/groups/v1/groups/e2e-group@example.test" \
  -d '{"archiveOnly":"true","whoCanPostMessage":"NONE_CAN_POST"}'
gws -X PATCH "$E2E_GWS/v1/groups/$E2E_GROUP?updateMask=labels" \
  -d '{"labels":{"cloudidentity.googleapis.com/groups.discussion_forum":"","cloudidentity.googleapis.com/groups.security":""}}'
```

Verify through fresh reads:

```sh
gws "$E2E_GWS/admin/directory/v1/groups/$E2E_GROUP/members/$E2E_DST" | jq -e '.role == "MANAGER"'
gws "$E2E_GWS/groups/v1/groups/e2e-group@example.test" | jq -e '.archiveOnly == "true" and .whoCanPostMessage == "NONE_CAN_POST"'
gws "$E2E_GWS/v1/groups/$E2E_GROUP" | jq -e '.labels | has("cloudidentity.googleapis.com/groups.security")'
```

## 5. Write spreadsheet data and an organization chart

```sh
gws -X POST "$E2E_GWS/v4/spreadsheets" -d '{"properties":{"title":"E2E Organization"}}' > "$E2E_WORK/sheet.json"
E2E_SHEET=$(jq -er .spreadsheetId "$E2E_WORK/sheet.json")
gws -X PUT "$E2E_GWS/v4/spreadsheets/$E2E_SHEET/values/Sheet1!A1?valueInputOption=RAW" \
  -d '{"values":[["Name","Manager"],["Chief",""],["Report","Chief"]]}'
gws -X POST "$E2E_GWS/v4/spreadsheets/$E2E_SHEET:batchUpdate" \
  -d '{"requests":[{"addChart":{"chart":{"spec":{"title":"E2E","orgChart":{"labels":{"sourceRange":{"sources":[{"sheetId":0,"startRowIndex":1,"endRowIndex":3,"endColumnIndex":1}]}}}},"position":{"newSheet":true}}}}]}'
gws "$E2E_GWS/v4/spreadsheets/$E2E_SHEET/values/Sheet1!A1:B3" | jq -e '.values == [["Name","Manager"],["Chief"],["Report","Chief"]]'
gws "$E2E_GWS/v4/spreadsheets/$E2E_SHEET" | jq -e '(.sheets | length) == 2 and (.sheets[1].charts | length) == 1'
```

## 6. Transfer modeled Drive and Calendar ownership, then suspend the source

The `_floci/fixtures` routes seed modeled resources; they are explicitly outside Google's API namespaces.

```sh
gws -X POST "$E2E_GWS/_floci/fixtures/drive/files" -d "{\"ownerUserId\":\"$E2E_SRC\",\"shared\":true}" > "$E2E_WORK/file.json"
gws -X POST "$E2E_GWS/_floci/fixtures/calendar/events" \
  -d "{\"ownerUserId\":\"$E2E_SRC\",\"startTime\":\"2099-01-01T00:00:00Z\",\"private\":false,\"primaryCalendar\":true,\"hasGuestOrResource\":true}" > "$E2E_WORK/event.json"
E2E_FILE=$(jq -er .id "$E2E_WORK/file.json")
E2E_EVENT=$(jq -er .id "$E2E_WORK/event.json")
gws -X POST "$E2E_GWS/admin/datatransfer/v1/transfers" \
  -d "{\"oldOwnerUserId\":\"$E2E_SRC\",\"newOwnerUserId\":\"$E2E_DST\",\"applicationDataTransfers\":[{\"applicationId\":\"55656082996\"},{\"applicationId\":\"435070579839\"}]}" > "$E2E_WORK/transfer.json"
E2E_TRANSFER=$(jq -er .id "$E2E_WORK/transfer.json")
gws "$E2E_GWS/admin/datatransfer/v1/transfers/$E2E_TRANSFER" | jq -e '.overallTransferStatusCode == "COMPLETED"'
gws "$E2E_GWS/_floci/fixtures/drive/files/$E2E_FILE" | jq -e --arg owner "$E2E_DST" '.ownerUserId == $owner'
gws "$E2E_GWS/_floci/fixtures/calendar/events/$E2E_EVENT" | jq -e --arg owner "$E2E_DST" '.ownerUserId == $owner'
gws -X PATCH "$E2E_GWS/admin/directory/v1/users/$E2E_SRC" -d '{"suspended":true}'
```

## 7. Confirm rejected requests have no effect

Capture full state before each rejection; `cmp` must report equality afterward. Use curl without `--fail` here to inspect the expected error codes.

```sh
gws "$E2E_GWS/_floci/state" | jq -S . > "$E2E_WORK/before.json"
curl -sS -o "$E2E_WORK/error.json" -w '%{http_code}\n' -H "Authorization: Bearer $E2E_TOKEN" -H 'Content-Type: application/json' \
  -X POST "$E2E_GWS/admin/directory/v1/groups" -d '{"email":"e2e-group@example.test","name":"Duplicate"}'
# Expect 409.
curl -sS -o "$E2E_WORK/error.json" -w '%{http_code}\n' -H "Authorization: Bearer $E2E_TOKEN" -H 'Content-Type: application/json' \
  -X PATCH "$E2E_GWS/admin/directory/v1/groups/$E2E_GROUP/members/$E2E_DST" -d '{"role":"INVALID"}'
# Expect 400.
curl -sS -o "$E2E_WORK/error.json" -w '%{http_code}\n' -H "Authorization: Bearer $E2E_TOKEN" -H 'Content-Type: application/json' \
  -X POST "$E2E_GWS/v4/spreadsheets/$E2E_SHEET:batchUpdate" -d '{"requests":[{"deleteSheet":{"sheetId":0}}]}'
# Expect 501: a valid upstream operation outside the emulator's supported scope.
gws "$E2E_GWS/_floci/state" | jq -S . > "$E2E_WORK/after.json"
cmp "$E2E_WORK/before.json" "$E2E_WORK/after.json"
```

## 8. Exercise an independent GCP SDK-equivalent request path

```sh
gws -X PUT "$E2E_GCP/v1/projects/e2e-project/topics/e2e-events" -d '{}'
gws -X PUT "$E2E_GCP/v1/projects/e2e-project/subscriptions/e2e-events" \
  -d '{"topic":"projects/e2e-project/topics/e2e-events","ackDeadlineSeconds":10}'
```

The automated version performs these calls through Google's official Pub/Sub Go client.

## 9. Check clean restart and forced-restart replay

Save full Workspace state, restart both emulators, then compare it:

```sh
gws "$E2E_GWS/_floci/state" | jq -S . > "$E2E_WORK/expected.json"
dc stop --timeout 15 floci-gws floci-gcp
for service in floci-gws floci-gcp; do
  docker inspect --format '{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}}' "$(dc ps -a -q "$service")"
done
dc up -d --wait --wait-timeout 90 floci-gws floci-gcp
gws "$E2E_GWS/_floci/state" | jq -S . > "$E2E_WORK/restarted.json"
cmp "$E2E_WORK/expected.json" "$E2E_WORK/restarted.json"
```

For the stop check, expect `exited 0 false` for floci-gws. floci-gcp can also exit with 143 after handling SIGTERM. Exit 137 indicates a kill.

Repeat the independent membership, settings, security label, spreadsheet, chart, transfer, owner and suspended-user GET checks from steps 4–6. The source user must still be suspended. Publish and pull a fresh GCP message to verify the independent request path after restart (this does not assert GCP queue durability):

```sh
(
  set -e
  gws -X POST "$E2E_GCP/v1/projects/e2e-project/topics/e2e-events:publish" \
    -d '{"messages":[{"data":"ZTJl"}]}' > "$E2E_WORK/publish.json"
  E2E_MESSAGE=$(jq -er '.messageIds[0]' "$E2E_WORK/publish.json")
  for attempt in 1 2 3 4 5 6 7 8 9 10; do
    gws -X POST "$E2E_GCP/v1/projects/e2e-project/subscriptions/e2e-events:pull" \
      -d '{"maxMessages":1,"returnImmediately":true}' > "$E2E_WORK/pull.json"
    if E2E_ACK=$(jq -er --arg id "$E2E_MESSAGE" '
      .receivedMessages[]? | select(.message.messageId == $id and .message.data == "ZTJl") | .ackId
    ' "$E2E_WORK/pull.json"); then
      gws -X POST "$E2E_GCP/v1/projects/e2e-project/subscriptions/e2e-events:acknowledge" \
        -d "{\"ackIds\":[\"$E2E_ACK\"]}"
      exit 0
    fi
    sleep 1
  done
  echo "Published message not received: $E2E_MESSAGE" >&2
  exit 1
)
```

Stop the callback helper with Ctrl-C. While it is offline, enqueue another notification and force-kill both emulators:

```sh
gws -X POST "$E2E_GWS/admin/directory/v1/groups" -d '{"email":"e2e-replay@example.test","name":"E2E Replay"}'
gws "$E2E_GWS/_floci/state" | jq -S . > "$E2E_WORK/expected.json"
dc kill floci-gws floci-gcp
dc up -d --wait --wait-timeout 90 floci-gws floci-gcp
gws "$E2E_GWS/_floci/state" | jq -S . > "$E2E_WORK/restarted.json"
cmp "$E2E_WORK/expected.json" "$E2E_WORK/restarted.json"
```

Restart the callback helper with the same command, token, and log from step 1. Expect the original channel's `CREATE_GROUP` message number `3`, with `GROUP_EMAIL=e2e-replay@example.test`. No new watch is registered. Repeat the Workspace GET checks and the GCP publish/pull/acknowledge check. Duplicate deliveries around acknowledgement are allowed; channel ID and message number identify the same delivery.

## 10. Stop the watch, verify deletion, and clean up

```sh
gws -X POST "$E2E_GWS/admin/reports_v1/channels/stop" --data-binary @"$E2E_WORK/channel.json"
gws -X DELETE "$E2E_GWS/admin/directory/v1/groups/$E2E_GROUP"
curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $E2E_TOKEN" "$E2E_GWS/admin/directory/v1/groups/$E2E_GROUP"
# Expect 404.
dc --profile e2e --profile smoke down --volumes --remove-orphans
rm -rf "$E2E_WORK"
```

Stop the callback helper. The automated gate removes its own uniquely named containers, networks and volumes even on failure. This manual stack remains running until the explicit cleanup above.

## Additional lifecycle smoke coverage

The E2E gate also runs the repository's existing `standalone-smoke` client. Its additional CRUD/lifecycle operations can be repeated with curl using fresh disposable records: GET/list groups and users (`?customer=my_customer`), PATCH group description, sparse PUT group name/email, PATCH collaborative inbox followed by GET, PATCH user recovery email, sparse PUT user name, change a member role MEMBER → OWNER → MANAGER and DELETE the member. For account offboarding, repeat the transfer/ownership GETs above, PATCH `archived=true`, PATCH `suspended=true`, DELETE the source, verify transferred owners are unchanged, then POST `/admin/directory/v1/users/{sourceId}/undelete` with `{"orgUnitPath":"/"}` and GET the restored archive/suspension fields. Watch user changes with the separate `/admin/directory/v1/users/watch` channel (`event=add` or `event=update`); its states are `add`/`update`, not Reports event names. Delete the test group and confirm both GET 404 and absence from list. GET `/admin/reports/v1/activity/users/all/applications/admin?eventName=UPDATE_GROUP_MEMBER` to verify the modeled role-change audit.

## Merge gate and limits

GitHub Actions runs **Workspace E2E gate** for pull requests, merge queues, and pushes to main. Select that exact check as required when branch protection is available. GitHub currently returns HTTP 403 requiring GitHub Pro or a public repository for branch protection on this private repository; the workflow runs and fails normally, but enforcement cannot be claimed until that setting is available and configured. No live Google compatibility, scope enforcement, or downstream application validation is inferred from this local test.
