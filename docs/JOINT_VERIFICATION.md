# Joint Workspace and GCP verification

Run `python3 scripts/e2e` from this repository. It builds the server, repository-owned SDK scenario and standalone smoke image; starts a digest-pinned floci-gcp image on an isolated internal network; verifies clean/forced restart and queued notification replay; and removes its containers, network, volumes, and test image tags on teardown. No downstream application, image or checkout is required.

The scenario uses official Directory, Groups Settings, Reports, Data Transfer, Cloud Identity, Sheets and Pub/Sub Go clients. It verifies JWT-shaped local exchange and outgoing bearer propagation, group/user/member state, paired lock-down settings, security labels, spreadsheet values/chart, transferred Drive/Calendar owners, rejected requests without state changes, full Workspace snapshot equality across restarts, and replay on the original watch. It makes a fresh GCP SDK request after each restart; GCP queue durability is not a Workspace acceptance requirement. The standalone lifecycle smoke also runs on the joint network. For browser sign-in and Pub/Sub, run the separate [Chromium check](OIDC_SUPPORT.md#verification).

Follow [manual E2E verification](E2E_MANUAL.md) for the same steps through curl, including an explicit loopback port override and a small HTTP callback receiver. That manual stack stays running until the human cleans it up.

The floci-gcp token endpoint issues an opaque local bearer. The joint smoke app verifies exchange and propagation in Workspace local mode. Use the independent [DWD workflow](DWD_SUPPORT.md#verification) to verify delegated subjects, scopes, and roles. [How to report test evidence](COVERAGE.md#report-what-was-verified)
