<p align="center">
  <img src=".github/assets/starry-logo.png" alt="Starry logo" width="120" height="120">
</p>
<h1 align="center">Starry CLI</h1>
<p align="center"><strong>English</strong> · <a href="README.zh-CN.md">简体中文</a></p>

Use [Starry](https://dustarry.com) from your terminal: browse the community, publish posts, and find or manage characters, worldbooks, Skills, and collections. You can also bring these commands to assistants that support Skills.

This repository also contains the `starry-mcp` server. Both executables share the same Go module, HTTP SDK and [action definitions](pkg/actions/). See [MCP setup](MCP.md) for deployment and authorization.

## Install

Download the archive for macOS, Linux, or Windows from [GitHub Releases](https://github.com/BiluoViS/starry-cli/releases). Extract it and add the directory containing `starry-cli` to `PATH`. See the [installation guide](INSTALL.md) to verify your download.

```sh
starry-cli login
starry-cli whoami
starry-cli --help
```

`login` opens your browser to authorize the CLI. Use `whoami` to check your identity and permissions.

## Terminal Workspace Host (no cloud login)

On macOS/Linux, the standalone CLI installs a prepared complete Workspace package with `device host-install --package ABS_DISTRIBUTION --programs-sha256 TRUSTED_DIGEST`. Obtain the manifest digest from trusted release verification. Every listed file, nested executable and library is verified and copied to the user config directory under `starry-workspace/programs`; `--program-directory` selects another private managed directory. The installed service does not depend on the original package location.

`device host-start --workspace ABS_PRIVATE_DIR` starts or reuses a detached shared service. Closing the terminal does not stop it. Use `--foreground` for diagnostics, or `--create` to create the explicitly selected new workspace under a private parent. Existing native layouts are not migrated. `device host-discover --workspace ABS_PRIVATE_DIR` checks protected public discovery, the actual trusted process image, stable library identity and HTTP process generation. A restart may select a new port; discovery never returns credentials. The CLI inside a complete package can also start it directly with `--programs-sha256`.

To pair without a GUI, pass `--edition-pairing-file ABS_NEW_FILE` at startup under a protected, non-symlink directory. On macOS/Linux use `device pair --invite-file ABS_PRIVATE_INVITE --grant-file ABS_NEW_FILE` in the second terminal. Do not paste, print or share the one-use ticket or grant; the CLI never reads the administrative discovery receipt. Existing destinations are refused.

For persistent local management, use `device local-pair --workspace-root ABS_PRIVATE_DIR --ticket-file ABS_PRIVATE_DIR/runtime/admin-pairing-ticket --credential-file ABS_NEW_FILE`. A normal writer can use `runtime/pairing-ticket`. Local commands accept `--workspace-root` and `--credential-file` instead of explicit address/identity/grant options, verify the selected library and renew the same revocable registration locally. Renewal preserves scopes and does not require cloud login after the 30-day session window. Administrators revoke a registration with `local-revoke --client-id ID`.

For a persistent edition reader, pass the private invitation JSON from `device local-reader-invite` (or `host-start --edition-pairing-file`) to `local-pair --scope editionRead --ticket-file ABS_INVITATION`. Pair before the invitation expires; an administrator can issue a fresh reader invitation without restarting the Host. `local-renew` checks the current registration. The short-lived session grant is not refreshed on disk because each local command obtains its own session from that registration.

For a running Host, an administrator can issue a one-use invitation without a restart: `device local-reader-invite --workspace-root ABS_PRIVATE_DIR --credential-file ABS_ADMIN_FILE --output ABS_NEW_INVITATION`. This creates a private file for an edition reader, such as DeepSeek Harness, and prints only success. Use `connection` and `ticket` in their separate pairing fields in Harness, or consume the file once with `device pair --invite-file ABS_NEW_INVITATION --grant-file ABS_NEW_GRANT`. Keep administrator credentials separate from either form of reader pairing.

`host-stop`, `host-restart` and `host-upgrade` require the selected library's admin credential. The explicit `host-upgrade` command verifies and stages the new complete package before draining the old owner and selecting the installed program. It requires a compatible protocol and data format. Windows permission/process management and the remaining platform acceptance matrix are still unverified.

### Back up one installed edition

On macOS/Linux use `device backup-export --origin URL --workspace ID --instance ID --components SHA256 --grant-file FILE --edition SHA256 --output ABS_NEW_ARCHIVE` with your explicitly paired Host. The destination must be new, on a filesystem supporting hard links, in a protected directory. The CLI publishes a complete private (0600) archive or leaves the destination untouched. **It is not encrypted**; protect it as personal data. No pairing grant, account receipt, or runtime permissions are added.

Keep the edition digest separately. `device backup-verify --edition EXPECTED_SHA256 --input ABS_ARCHIVE` checks the bytes offline. The fixed backup is a deterministic stored ZIP: the exact `manifest.json` followed by unique `blobs/<sha256>` ordered by digest. Payloads carry Skill files inline; their inventory, media, and all reachable revisions are checked. Limits: 256 nodes, 64 MiB of node payloads, 4,096 distinct blobs, 128 MiB per blob and 512 MiB of distinct blobs. The archive itself is capped at 514 MiB to allow for the manifest and ZIP overhead. Do not unpack and repack it.

Export and offline verification both report actual ZIP and content bytes and whether both Host limits are met (`fits_host_size_limits`): 130 MiB for the ZIP request and 128 MiB for the manifest plus distinct blobs. Verify again before repair or restore. `verified` confirms archive integrity; even when the archive fits, the target library, permissions, free space and runtime still require separate checks.

Repair is a separate administrative write for a **previously installed** edition: `device backup-repair --origin URL --workspace ID --instance ID --components SHA256 --grant-file ADMIN_FILE --edition EXPECTED_SHA256 --input ABS_ARCHIVE --operation-id ID`. The CLI rejects an archive over the request limit before connecting or renewing a local credential. It verifies a private snapshot before uploading, checks that the grant has read/write/administer, and sends only that same archive to the pinned loopback Host. An edition reader cannot repair, and a backup alone does not establish installation or authority on a different Host. Only a `ready` receipt for the same edition confirms success. Preserve the operation ID to query its original result after a lost response or restart. Cancellation before visibility prevents commit; cancellation after visibility returns the committed receipt.

To restore the archive as local content, use `device backup-restore --workspace-root ABS_PRIVATE_DIR --credential-file ABS_WRITER_FILE --edition EXPECTED_SHA256 --input ABS_ARCHIVE --operation-id ID`. Source declarations remain unverified. The same Host size limits apply, and the archive does not restore official rights, chat history, memory or credentials.

### Import a local file as a device draft

`device import-draft --origin URL --workspace ID --instance ID --components SHA256 --grant-file WRITER_FILE --type character --format json --input ABS_CARD --operation-id INTENT_KEY`

Use a grant with write scope for this exact Host. The `--edition-pairing-file` reader invite cannot write. For private terminal bootstrap, the Host writes `runtime/pairing-ticket` under the selected workspace; its owner can use the explicit identity form of `device pair`, reading the ticket privately via `STARRY_DEVICE_TICKET`, never printing it. No cloud login is required. The command creates a device draft, importing embedded books; it does not grant official provenance, create an installed edition, sync or publish. After an unknown outcome, retry with exactly the same operation key and unchanged file bytes. Device staging allows files up to 64 MiB; supported formats are `character`: `json`, `png`, `charx`, `starry`; `worldbook`: `json`; `skill`: `md`, `zip`, `starry`; `collection`: `starry`.

To make the draft available as a fixed edition, run `device source-graph --workspace-root ABS_PRIVATE_DIR --credential-file ABS_WRITER_FILE --id DRAFT_ID` with the ID from import. Use its `revision` in `device freeze --workspace-root ABS_PRIVATE_DIR --credential-file ABS_WRITER_FILE --id DRAFT_ID --expected-revision GRAPH_SHA256 --operation-id INTENT_KEY`. Use a new operation key for the freeze. The source remains an independent draft; if it changes before freezing, inspect the latest graph first.

## Multilingual search

`starry-cli search --input -` searches Community posts. `starry-cli asset search --input -` searches published resources in the granted types. Both accept `{"keyword":"薄荷","languages":["ja","en"],"sort":"relevance"}`.

Repeat the filters and page size when passing `data.page.nextCursor` as `cursor`. A `round_limit` ends the relevance window; refine the keyword or start again with `sort: "new"`. Expired or mismatched cursors return an error. Drop the cursor to start a fresh first page. The server returns available translation addresses in `translations`.

Starry shares read quotas across credentials owned by the same account. HTTP 429 indicates a rate or account snapshot limit; HTTP 503 indicates service capacity or an unavailable dependency. Inspect the error code and `retryAfterSeconds` before retrying. CLI reads do not submit human exposure reports.

## Skills and development

- Add [Community](skills/starry-community/SKILL.md), [Characters](skills/starry-character/SKILL.md), [Worldbooks](skills/starry-worldbook/SKILL.md), or [Skills and Collections](skills/starry-assets/SKILL.md) to your assistant as needed. The release page also provides a separate Skills archive.
- See the [file guide](FILES.md) for imports, exports, and images. Go applications can use the [`pkg/community`](pkg/community) SDK. With Go 1.25 or later, build either executable using `GOWORK=off go build ./cmd/starry-cli` or `GOWORK=off go build ./cmd/starry-mcp`. The CLI does not import the MCP SDK or gateway.

## License

The project is licensed under [Apache 2.0](LICENSE). Bundled third-party components follow their own licenses.
