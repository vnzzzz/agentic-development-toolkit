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

## ホストワーカーの試行

[ワーカー](docs/worker.ja.md)はホスト、Dockerデーモン、固定イメージ、基点のコード、依頼するOwnerを信頼します。作業記録はすべてのcheckoutの外に非公開で置きます。単一リポジトリのGitHub Appインストールトークンはホストだけに渡します。どちらのコンテナにもホストのホームやDocker socket、本番・配信の認証情報、DBアクセスを渡しません。実装用は内部ネットワークで外部への通信先を別途制限します。Claudeの認証情報を読めるため、信頼できないコードは扱いません。検証用にはサービスの認証情報、セッション、ネットワークを渡しません。公開を有効にする前に連鎖するワークフローを確認し、Appにmain更新の例外を付与せず、独立CIとOwnerの最終承認を維持します。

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

## Dispatcher workerと送信内容

- Claude workerは、operatorが用意した専用`CLAUDE_CONFIG_DIR`（対話用homeは使わず、認証情報はcopyしない）、`--setting-sources user,project`、hook・project MCP・claude.ai connectorを無効化するflag設定、明示的に空のstrict MCP設定、toolの許可listで実行する。CLIが報告する実効のtool/MCP/pluginは実行後に検査する（CLIがbuiltinと報告するpluginのみ許可）。想定外の証跡は公開を停止する。pluginの実行防止や独立した由来証明ではない。Bashを公開する場合は`dontAsk`でもCLI組込みの読み取り系commandを実行できる。validation commandは追加の明示承認であり、排他的shell allowlistではない。agent選択のBashが不要なら固定`command` profileを使う。これはこのCLI versionでの起動時強制または観測であり、OS sandboxではない。managed設定、導入済みplugin、信頼済みrepositoryのproject指示はoperator信頼のままである。Codexは専用`CODEX_HOME`、workspace-write sandbox、`approval_policy="never"`、無効なnetworkを維持する。
- 結果公開および関連する候補pushの前に、送信する結果本文そのものと、pushする場合は候補commit差分そのものを、固定versionのGitleaks（内蔵rule、隔離環境）でscanする。検出、scanner失敗、timeout、scannerの不完全実行、検査不能（非text、過大、非通常）な内容は、pushもcommentもfail closedでblockし、自動redactionやbypass、scanner生出力、再実行はない。偶発的露出を減らすが不在の証明ではない。表示するreportは送信本文のscan前に長さ制限・無害化を行う場合があるが、secret除去の仕組みではなく、localの元reportが安全であることも証明しない。履歴、保護されたlocal store、固定語彙のstatus/reaction metadataはscan対象外。

範囲・制限・導入は[Dispatcher実行契約](docs/dispatcher-pilot.ja.md#worker分離と送信前secret-scan)を参照。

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

### Repository security CI

既存の`security` workflowで、Dispatcherと同じ固定versionのGitleaks installer・内蔵ruleを用い、commit済みsource snapshotを検査する。中立file名・clean環境を使用し、repository側configやinline allowによる上書きを許さない。非通常file・非text・2 MiB超はfail closedとする。scanner出力を破棄し、固定の結果分類だけを記録する。実scannerのcanary・coupled-publication testも実行する。source内容の検査であり、Git履歴・file名・consumer data・生成artifactのscanではない。固定versionのgovulncheckでLinux amd64/arm64のGo buildにおける到達可能な脆弱性を検査し、検査失敗・到達可能な指摘をCI失敗とする。zizmorはMediumを報告してreview対象とし、Highまたはtool失敗で停止する。workflow書込権限は不要。
