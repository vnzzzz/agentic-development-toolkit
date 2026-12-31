# 共通Dev Container Feature

[English](dev-container-feature.md)

`agent-dev`は、Claude CodeやCodexを使う開発環境へ既存ツールと認証設定を共通構成で導入するDev Container Featureです。プロジェクト固有のランタイムや依存関係は各プロジェクトで管理します。

## 提供範囲

### ツール

| 導入対象 | 現在の指定 | バージョン方針 | 備考 |
|---|---|---|---|
| Node.js | `22` | 22系の最新版 | `node:1` Featureから導入[^3] |
| GitHub CLI | `latest` | ビルド時点の最新版 | `github-cli:1` Featureから導入[^4] |
| Claude Code CLI | `latest` | ビルド時点のnpm最新版 | `claudeCodeVersion`で固定可能 |
| Codex CLI | `latest` | ビルド時点のnpm最新版 | `codexVersion`で固定可能 |
| Claude Code VS Code拡張 | `anthropic.claude-code` | 未固定 | Marketplace版を利用[^5] |
| ChatGPT VS Code拡張 | `openai.chatgpt` | 未固定 | Marketplace版を利用[^5] |
| [vnzzzz/agent-skills](https://github.com/vnzzzz/agent-skills) | 既定ブランチ | 未固定 | post-create時点の内容をClaude Code / Codexへ導入 |
| `agent-dispatcher` | 同梱static Linux amd64/arm64 executable | Feature version | 任意利用のGo Dispatcher。追加runtimeなし、自動起動は既定で無効（[lifecycle](dispatcher-lifecycle.ja.md)） |
| Gitleaks | 同梱Linux amd64/arm64公式release | Dispatcher scanner version | 公式archiveのSHA-256固定、consumer側download・Go SDK不要 |
| 基本ツール | OSパッケージリポジトリ | 未固定 | `git`、`curl`、`jq`、`make`、`openssl`、`shellcheck`、`unzip`、`zip`等 |

Claude Code / Codex CLIのバージョン指定は`src/agent-dev/devcontainer-feature.json`を正本とします。既定値はどちらもnpmの`latest`タグで、具体的なバージョンも指定できます。固定指定した場合、インストール時にバージョン一致を確認します。

`latest`は**Dev Containerをビルドするたびに**解決され、起動するたびには更新されません。Featureのdigestを固定していても、再ビルド時にCLIが新しくなる場合があります。既存コンテナは自動更新されず、Claude Codeの自動更新も無効のままです。

両CLIはDev Containerのremote user権限で、Node Featureのnpm global prefixに導入します。起動済みコンテナでも、そのユーザーから`sudo`なしで更新できます。

```bash
npm install --global @openai/codex@latest
npm install --global @anthropic-ai/claude-code@latest
```

この権限修正が反映されるのは、agent-dev 1.2.1以降を使用して**再ビルドしたコンテナ**です。1.2.0で作成済みのコンテナ内のroot所有パッケージは、公開済みの修正版へ更新して再ビルドするまで残ります。

Node Featureが管理するnvmのnpm prefixは変更しません。`NPM_CONFIG_PREFIX`やユーザーの`.npmrc`に`prefix`を設定すると`nvm use`が動作しなくなる場合があるため、設定しないでください。CLIのバージョンを固定指定している場合、手動更新後も再ビルド時には指定バージョンが再インストールされます。

### 認証関連

| 機能 | 内容 |
|---|---|
| `agent-github-auth` | GitHub Appを使ってGitHub操作とcommitのAuthor / Committerをエージェント単位で分離 |
| 認証用ボリューム | Claude Code、Codex、GitHub CLIの認証領域を分離 |
| GitHub App設定領域 | エージェントごとのGitHub App設定を分離 |

認証情報の保存方式や寿命を含むセキュリティ境界は[SECURITY.ja.md](../SECURITY.ja.md)を参照してください。GitHub Appの設定方法は[GitHub Appによるエージェント認証](github-agent-identity.ja.md)を参照してください。

### バージョン固定の範囲

`.devcontainer-lock.json`は`agent-dev`と依存Featureのバージョン、digestを固定します。Featureのインストール時に外部から解決するツール、post-createで取得する`vnzzzz/agent-skills`、VS Code Marketplaceの拡張機能は固定しません。[^6] post-createはCLIごとに実CLI version、local marketplace checkout revision、導入済みplugin version、およびcleanなGit checkoutの`plugins/agent-skills`と導入済みcopyが一致する場合のplugin revisionを安全なfieldとして記録します。Claude Codeで観測されたcache直下の空のruntime directory `.in_use` は、symlinkではなく、導入記録の`gitCommitSha`がcheckoutと一致し、それ以外の内容が一致する場合だけ比較対象外とします。通常file・非空directory・symlink・source側やnestedの`.in_use`は除外しません。marketplace revisionはremote HEADではありません。metadata欠落、非Git/dirty source、cache不一致の場合は未検証fieldを`unknown`とし、install時点の証跡であってlockや継続監視ではありません。source URL・生metadata・private pathは出力しません。latest既定と既存source overrideは変更しません。

`agent-dev:1`は`2.x`へ自動移行しません。

対象はDebian / Ubuntu系のLinux amd64またはarm64 Dev Containerです。Dev Container Featureの仕様は公式資料を参照してください。[^1][^2]

## 導入

`.devcontainer/devcontainer.json`の`features`に追加します。

```json
{
  "name": "example-project",
  "image": "mcr.microsoft.com/devcontainers/base:bookworm",
  "features": {
    "ghcr.io/vnzzzz/agentic-development-toolkit/agent-dev:2": {}
  },
  "remoteUser": "vscode"
}
```

### 任意の共有開発サービス

[docker-manager](https://github.com/vnzzzz/docker-manager/blob/main/docs/integration.md) を使う場合は、利用側のCompose設定を別のoverrideファイルに分ける。単独開発時は読み込まない。ホスト上の共有stackのディレクトリで `docker compose ps` を実行し、必要なnetwork名と、Keycloakを使う場合はそのhealthを確認する。共有stackを利用できなければoverrideは無効のままにする。

リンク先の例に従い、対象serviceだけに経路を設定する。default networkを維持し、転送先にはコンテナ内の待受portを指定してホストからURLを確認する。コンテナから名前解決する場合は呼び出し元serviceでもDNSを確認する。FeatureにDocker socketや管理者の認証情報を渡す必要はない。

## 更新

Dev Containers CLIで確認・更新します。

```bash
devcontainer outdated
devcontainer upgrade
```

更新後は`.devcontainer-lock.json`の差分を確認し、Dev Containerを再ビルドします。

## agent-devのバージョン

`agent-dev`はSemVerで管理します。

- patch: 後方互換な修正
- minor: 後方互換な機能追加
- major: 利用側の変更が必要な破壊的変更

次のversionはPR数ではなく、前回公開版から統合リリースに含まれる変更全体の互換性で決めます。複数PRで同じ未公開候補を共有でき、互換性区分が変わらなければPRごとのbumpは不要です。開発中の識別はmetadata version単体ではなくexact source commit SHAとCI証跡を使用し、release実行前に次のversionを確定します。候補決定前の開発checkoutは前回公開版のmetadata versionを保持する場合がありますが、公開物と同一であることを意味しません。

公開済みの特定バージョンは上書きしません。欠番を埋める目的だけの中間version公開は行いません。

<a id="release-workflow"></a>

## 開発とリリース

実装は`src/agent-dev/`、実コンテナを使うテストは`test/agent-dev/`にあります。Dispatcherのsource build時のみ`src/agent-dev/dispatcher-go/go.mod`で固定したGo toolchainを使用します。`make test`は両architectureのDispatcher buildと固定版公式Gitleaks archive（`scripts/install-gitleaks.sh`参照）の同梱後にFeature結合testを行います。既存手動release workflowでbundleをbuild・検証して公開し、consumer installは同梱checksumとnative scanner versionを確認します。scannerと上流licenseをFeatureに含めるためconsumer側download・Go SDKは不要です。

```bash
make validate
make test
```

Feature 2.0.0はDispatcher policyの破壊的変更（専用Claude設定・明示scanner、用途別認証、`max_turns`廃止）を導入しました。2.1.0 sourceはそのcontractを維持しながらscannerを同梱し、検証済みcommand-only catalogで専用Claude設定を省略可能にします。[policy仕様](dispatcher-pilot.ja.md)を参照し、2.1.0の機能利用前に導入済みFeatureを確認します。既存の`agent-dev:1`参照は公開済み1.x系を維持し、2.xの採用には公開後にconsumerのFeature参照を明示的に変更します。

リリース対象の変更は`feature-ci`と`security`が成功してからマージします。上記の統合リリース方針で次のFeature versionを確定し、`main`のexact release sourceのCI成功を確認してから`.github/workflows/release-feature.yml`を手動実行します。既存の未公開version検査は引き続き必須で、公開済みversionを保持したsourceでreleaseを実行しません。

release workflowでは固定版ORAS 1.3.0で既存GHCR packageのtag一覧を完全取得し、exact versionの未公開を確認する。取得不能・空・不正・照会失敗は停止する。公開はworkflow固有の`GITHUB_TOKEN`を使う。公開後はexact tagを解決しmanifest・Feature layer digestを確認し、同梱Feature metadata・両architectureのDispatcher/Gitleaks binary・scanner license/version・SHA256SUMSをreadbackしてbuild済みfileと照合する。すべて一致した場合のみ元commit・exact Feature version・OCI digest・同梱fileのchecksumをjob summaryに記録する。readback失敗は公開を取り消さないため、公開済みversionを調査し無条件に再実行しない。署名付きattestationではなくrelease証跡である。

このリポジトリ自身のDev Containerは公開済み`agent-dev:2`を利用し、未公開バージョンを`.devcontainer-lock.json`へ先行反映しません。

### Dispatcherの開発・保守

Toolkit自身のDev ContainerはupdateContentCommandで `.devcontainer/setup-go.sh` を実行し、moduleの `go.mod` に記載されたexact Go SDKを導入します。公式archiveと公式公開SHA-256を照合してremote userのhome以下に保存し、導入済みversionは再利用します。sudo、追加container権限、host側install、consumer側Go SDKは不要です。標準Go VS Code extensionはToolkit workspaceだけに設定します。versionを別fileに重複記載せず、CIも同じmoduleから選びます。開発用PATHはToolkitのDev Containerだけで設定し、Featureには含めません。

```bash
go version
make dispatcher-fmt    # Go source整形
make dispatcher-check  # exact SDK・unit test・go vet
make dispatcher-build  # 両architecture binary・scanner・checksum
make validate          # repository全体の検証
make test              # buildと実Feature結合test
```

Toolkit Dev Container内で実行します。実scannerの対照テストは `bash scripts/install-gitleaks.sh /absolute/private/bin` で固定版scannerをprivate directoryに導入し、`src/agent-dev/dispatcher-go` で `AGENT_DISPATCHER_GITLEAKS=/absolute/private/bin/gitleaks go test -run '^TestRealGitleaks' -v ./cmd/agent-dispatcher` を実行します。scanner未指定の場合はskipであり合格ではありません。Security CIは固定版実scannerで実行します。Go更新時はgo.modのexact patch versionを変更し、bootstrapを再実行（またはDev Containerをrebuild）、validation・release note/security確認の上PRを作成します。旧SDKは自動削除しません。生成binaryはGit管理せず既存release workflowで再生成し、consumerは固定Feature artifactを利用してsource buildしません。Toolkit自身のagent-dev lockは公開後のOwner更新まで公開済みversionのまま維持します。

## 参考資料

[^1]: [Dev Container Specification, Features](https://github.com/devcontainers/spec/blob/main/docs/specs/devcontainer-features.md)
[^2]: [Dev Containers, Authoring a Dev Container Feature](https://containers.dev/guide/author-a-feature)
[^3]: [Dev Containers Features, Node.js](https://github.com/devcontainers/features/tree/main/src/node)
[^4]: [Dev Containers Features, GitHub CLI](https://github.com/devcontainers/features/tree/main/src/github-cli)
[^5]: [Visual Studio Code, Supporting Remote Development](https://code.visualstudio.com/api/advanced-topics/remote-extensions)
[^6]: [Dev Container Specification, Lockfiles](https://github.com/devcontainers/spec/blob/main/docs/specs/devcontainer-lockfile.md)

`make dispatcher-race` はGo全suiteをRace Detector付きで実行し、既存Feature CIで選定した並行処理・復旧testを3回反復する。CGO・C compilerは検証時のみ必要で、release binaryはstaticのままrace instrumentationを含めない。実認証consumer testや最終security auditの代替ではない。
