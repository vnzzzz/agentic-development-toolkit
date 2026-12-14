# セキュリティポリシー

[English](SECURITY.md)

`agent-dev`は認証情報を扱うため、trusted repositoryでの利用を前提とします。認証済みcontainer内で同じuser権限により実行されるcodeは、そのuserが読めるcredentialへアクセスできます。

## Invariants

- credential、token、認証済みconfigをFeature source、test fixture、GHCR artifactへ含めない。
- hostのcredential directory、SSH directory、Docker socketをbind mountしない。
- Claude Code、Codex、GitHub CLIの認証状態を分離する。
- Agent identityへHuman PAT / Human `gh auth` credentialを流用しない。
- GitHub writeにはwrite主体ごとの専用GitHub Appを使用する。Dispatcherが唯一のGitHub write主体である場合、Claude/Codexなどローカル実装担当の個別GitHub Appは不要。これはCLIサービス認証とは区別する。
- GitHub App private keyをworkspace、repository、GHCR artifact、共有volumeへ保存しない。明示的に有効化したDev Container専用GitHub App volumeのみ許可する。
- Installation Tokenをdiskやcredential storeへ永続保存しない。
- GitHub Appのpermissionsとinstallation repository scopeは利用者がleast privilegeで設定する。

## Credential storage

Claude Code、Codex、Human用GitHub CLIの認証状態はDev Containerごとのnamed volumeへ分離します。

```text
agentic-dev-claude-${devcontainerId}
agentic-dev-codex-${devcontainerId}
agentic-dev-gh-${devcontainerId}
```

Dispatcher専用CLI homeは既存named volume内で分離できますが、同一UIDからのOSレベル隔離ではありません。通常homeのcredentialコピーは不要です。Installation Tokenは永続化しません。

named volumeはsecret vaultではありません。同じDocker daemonを操作できる主体はvolumeへアクセスできるため、Docker daemonをtrust boundaryとし、Agent ContainerへDocker socketをmountしません。

認証状態を破棄する場合はcontainerと対応volumeを削除し、必要に応じてprovider側でもsession / tokenをrevokeします。

## GitHub Agent identity

GitHub App private keyはcontainer-localな次のpathへ配置します。

```text
~/.config/agent-dev/github-apps/<profile>/private-key.pem
```

上記のvolatile pathは配布Featureの既定(`AGENT_GITHUB_APP_STORAGE=volatile`)で、rebuildで消失します。persistent pathは `/var/lib/agentic-dev/github-apps/<profile>/` です。Toolkit自身の `.devcontainer/devcontainer.json` は `persistent` を明示選択しており、Featureの既定ではありません。rebuild後の認証維持は未検証のため保証しません。trusted consumerは `AGENT_GITHUB_APP_STORAGE=persistent` を明示し、`/var/lib/agentic-dev/github-apps` にmountした専用 `agentic-dev-github-apps-${devcontainerId}` volumeのみを利用できます。configとkeyは明示削除まで残り、Docker daemon・backup・同一UIDからのアクセスリスクがあります。他containerと共有せず、漏えい時はGitHub側でkeyを失効させます。volume削除だけでは失効しません。mode間の自動移行・fallbackは行いません。credential directoryはmode `0700`、config / private keyはmode `0600`、current user ownershipを要求し、path途中を含むsymlinkを拒否します。

`agent-github-auth` sessionは次をfail-closedで保証します。

- activation時のrepositoryだけにscopeしたInstallation Tokenを発行する。
- Dispatcherの固定transportは有限の用途別permissionを要求し、発行応答を照合してから使用する。activationとrepository metadata読取はMetadata readのみ、API読取はendpoint別にIssues/Contents/Pull requests readのいずれか、comment APIはIssues writeとPull requests write（Contents権限なし）、Git fetchはContents read、Git pushはContents write、起動・公開前の確認も限定scopeとする。全てMetadata readを含む。Actions/Workflows権限は要求せず、広いtokenへのfallbackはしない。Dispatcher以外の手動wrapper操作はrepository scopeを使用する。Dispatcher profileのoperationは必ず明示的な用途を要求し、scopeなしのprobeはoperatorによる確認に限定する。operatorが明示する`status`・scopeなし`permissions`ではApp全実効権限を確認し即時失効できる。private keyを所持するprocessに対する強制境界ではない。
- ambient GitHub tokenや保存済みHuman `gh auth` accountと共存しない。
- `gh`は一時configを使い、`github.com`以外の明示targetをtoken発行前に拒否する。
- authenticated Git operationは別のAuthorization header / credential helperを検出したらtoken発行前に拒否する。
- GitHub SSH、interactive credential promptへfallbackしない。
- GitHub App API通信はuser curl configを読み込まずHTTPSだけを使用する。
- Bearer headerはcurlの標準入力から渡し、外部processの引数に含めない。`gh`子processには環境変数でtokenを渡すため、同一UIDからの保護ではなく露出削減である。
- 通常のGit/gh操作後にtoken失効を確認できなくても操作のexit codeは維持し、raw errorやsecretを含まない固定警告を出す。detached lifecycleには観測できたtransport警告件数`revoke_unconfirmed`を保持する。これを理由にremote writeを再実行しない。preflight失効はfail-closedのまま。強制終了時はcleanupできない場合がある。

これらはcredentialの誤利用を防ぐworkflow guardであり、同一user processをsandboxする機構ではありません。Agent processはprivate keyを読めるため、private key compromise時の最終的なrepository boundaryはGitHub App installation scopeです。runtime tokenのrepository scopeはdefense-in-depthです。

利用方法とGitHub App permissionsは[GitHub Agent identity](docs/github-agent-identity.ja.md)を参照してください。

## Release supply chain

- Claude Code / Codex CLIの既定はnpm `latest` dist-tag。再現可能なbuildにはexact versionを選択し、検証時は実際の導入versionを記録する。
- Node.js / GitHub CLIは公式Dev Container Featureから導入する。
- 外部GitHub Actionsはfull commit SHAへ固定する。
- release workflowは`contents: read`と`packages: write`だけを使用し、個人PATを使わない。
- published exact Feature versionはimmutableとして扱う。

release behaviorは[共通Dev Container Feature](docs/dev-container-feature.ja.md#release-workflow)を参照してください。

## Authoring boundary

repository自身の`.devcontainer/`は公開済みFeatureだけを利用し、編集中のFeature sourceを自己参照しません。実container testのためにdistributed FeatureへDocker socket mountやprivileged設定を追加しません。

Toolkit自身の `.devcontainer/devcontainer.json` ではCodex Linux bubblewrapのため外側Docker seccompを明示的に無効化する。trusted開発環境限定の判断であり、配布Featureの既定値にはしない。**container内の全process** の防御層が一つ減る。privileged、SYS_ADMIN追加、AppArmor上書き、setuid bubblewrap、Docker socketによる補償は行わない。非root実行・credential scope・Codex内部sandboxを維持する。CLI/runtimeの関連変更後はsandboxの実動作と書込/network制限を確認し、無制限実行へ自動fallbackしない。[OpenAI upstreamの判断](https://github.com/openai/codex/pull/17547) を参照。

## Reporting

Issueへcredentialや機密sourceを貼り付けません。再現に必要な最小情報と、機密情報を除去したoutputだけを共有してください。

## Supporting documents

- Feature contract: [docs/dev-container-feature.ja.md](docs/dev-container-feature.ja.md)
- GitHub Agent identity: [docs/github-agent-identity.ja.md](docs/github-agent-identity.ja.md)
- repository変更規則: [AGENTS.md](AGENTS.md)
