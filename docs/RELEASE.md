# Releases and GitHub Pages

The release workflow runs on stable Git tags in the form `vMAJOR.MINOR.PATCH`. It requires the tag to point to a commit on `main`, runs the Go race suite, and publishes a Linux amd64 and arm64 OCI image to GitHub Container Registry (GHCR). GitHub Releases record the version tag and image digest. Public repository visibility enables both release provenance and the Pages workflow for this project.

## Cut a release

Confirm that CI passed on the commit to release. Replace `v0.1.0` with the next version. Use a patch release for compatible fixes, a minor release for compatible features, and a major release for breaking changes.

```sh
git fetch origin main --tags
git tag -a v0.1.0 origin/main -m 'floci-gws v0.1.0'
git push origin refs/tags/v0.1.0
```

The workflow publishes `ghcr.io/misfitdev/flunky-gws:v0.1.0`, attests its multi-platform digest, verifies the attestation, and creates the GitHub Release. Use a new version for a new build after publication. If the workflow fails before the GitHub Release exists, inspect the failed step and rerun the workflow for the same tag. After the first publish, set the linked GHCR package’s visibility to **Public** in its package settings and confirm an unauthenticated pull.

## Verify and run an image

Copy the SHA-256 digest from the GitHub Release and use it in place of `DIGEST_FROM_RELEASE`.

```sh
image=ghcr.io/misfitdev/flunky-gws@sha256:DIGEST_FROM_RELEASE
gh attestation verify "oci://$image" --repo misfitdev/flunky-gws \
  --signer-workflow misfitdev/flunky-gws/.github/workflows/release.yml
docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  -e FLOCI_GWS_AUTH_MODE=local -p 127.0.0.1:4590:4590 "$image"
```

## Publish the static site

In the public repository’s **Settings → Pages**, choose **GitHub Actions** as the source. Run the **GitHub Pages** workflow on `main` for the first deployment. Later pushes to `main` that change `site/` or the Pages workflow deploy automatically. The hosted URL appears on the workflow’s `github-pages` deployment.
