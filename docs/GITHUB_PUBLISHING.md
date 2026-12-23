# Publishing Docker images

This document records the current GitHub publishing setup. Repository visibility and package visibility are separate; verify the GHCR package's access settings before directing users to pull it.

Branch pushes and pull requests run [CI](../.github/workflows/ci.yml) without publishing images. The [GHCR workflow](../.github/workflows/publish-ghcr.yml) runs when a new release tag reaches GitHub. Creating a local tag alone has no remote effect. The release calls the same CI workflow for the tagged revision. Only the publishing job receives package write permission.

- Repository name: `fix-multiplexer`
- Suggested description: `FIX 4.4 gateway in Go with QuickFIX/Go. Share one upstream session across clients, add read-only FIX subscribers, or learn from a runnable Docker example.`
- Website: `https://www.itbsllc.com/`
- Suggested topics: `fix-protocol`, `fixprotocol`, `fix-multiplexer`, `fix-proxy`, `fix-gateway`, `quickfix`, `quickfixgo`, `go`, `golang`, `fix44`, `drop-copy`, `fix-initiator`, `fix-acceptor`, `trading-systems`, `financial-markets`, `fintech`, `uat`, `fix-testing`, `docker`.
- License: Apache-2.0 for first-party work, subject to preserved third-party terms and review.
- Social preview idea: several independent FIX clients connecting through one gateway to one counterparty; show the actual session topology and avoid invented product screenshots.

The description and topics above are recommendations; this document does not apply them to GitHub. Edit them through the repository's **About** settings. GitHub's default repository search uses the name, description and topics; README content is searchable with `in:readme`. See [repository search](https://docs.github.com/en/search-github/searching-on-github/searching-for-repositories) and [repository topics](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/classifying-your-repository-with-topics). Use terms that describe the implemented behavior and intended audience.

## Publishing a release

1. Review the exact commit, compatibility notes, session recovery behavior and [release checklist](PUBLIC_RELEASE_CHECKLIST.md). Use a new stable tag such as `v0.4.0`. Check both Git and GHCR, as older manual images can exist without Git tags.
2. Push the reviewed commit and its annotated release tag. Push only the intended tag. For example, the commands below release the current `HEAD` from `main`.

```sh
git push origin main
git tag -a v0.4.0 -m "Release v0.4.0" HEAD
git push origin refs/tags/v0.4.0
```
3. Follow **Actions → Publish versioned GHCR image**. After CI passes, the job checks the tag against the checked-out commit, builds the image and verifies its version, configuration and three-client demo. The optional extended socket soak still requires a manual CI run.
4. Verify the release in GHCR. The versioned image is published first. If the version is the highest stable Git tag at checkout, the same image also gets `latest`. For deployments, pin the version or digest to control upgrades. Check the package's visibility separately.

Only new tags in the form `vMAJOR.MINOR.PATCH` qualify. Prereleases and build suffixes do not trigger publication. Leading zeroes fail validation. Tag updates and deletions do not publish. No `dev` image, GitHub Release page or Docker Hub upload is created. Restrict release tag creation to trusted maintainers with a GitHub ruleset.

If GHCR reports `unknown blob`, the workflow retries the same image after 5 seconds and again after 15 seconds. Other push errors stop the job immediately.

If a run fails, inspect it before retrying. A rerun reuses an existing versioned image with a matching revision label and refuses to replace a different revision. A newer Git tag can block promotion of an older version to `latest` even if that newer build failed. Never move a release tag to ship a fix. Use a new version.

If the publishing workflow itself needed a fix, choose **Actions → Publish versioned GHCR image → Run workflow** on `main` and enter the existing release tag. Recovery requires a tag pointing to a commit in the history of `main`. It runs CI and builds the image from that tagged commit using the updated workflow. The publish job verifies the tag still points to the tested commit.

## Version policy

During initial development, increment the minor number for significant features and the patch number for fixes. Describe configuration and storage changes in the release notes. For v1.0.0, define the supported configuration, CLI, FIX handling and persistence contracts, document upgrade and rollback, and validate recovery and deployment limits. After v1.0.0, follow [Semantic Versioning](https://semver.org/) for compatible fixes, additions and breaking changes. A version number does not confer venue certification or security approval.
