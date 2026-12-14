# Dispatcher

[English](dispatcher-pilot.md)

## 目的と範囲

[最上位の開発目的](development-purpose.ja.md)に従う。Dispatcherは任意の低resource・container-localのtask伝送/実行機構であり、開発の調整主体やOwnerの唯一の窓口ではない。consumer固有のcommand・依存関係・受入条件・data権限はconsumer repositoryまたはprivate local policyに置く。特定consumer依存、新規server・DB service・Docker socketは不要。[受入](dispatcher-acceptance.ja.md)に統合検証、[lifecycle](dispatcher-lifecycle.ja.md)にsession運用を記載する。

## 現行contract

Go Dispatcherは先行pilotで限定readonly・validationの往復を実証済み。Feature 2.0.0はworker・用途別transport・送信前scanの公開済みcontractを含む。現行は設定済み1 repository/Issueとexact workspace HEADに対応する。限定worktree sessionは固定local commit catalogまたは明示承認branch scopeを利用できる。限定worktree sessionでnamed execution profileを利用できる。Claude実装・同一PR公開は実機pilot証跡あり。新Codex実装と協働設定は新たな実機検証が必要。旧試作のjournalを再利用・resetしない。

実行ファイルはLinux単一processで既存Git・Claude・GitHub App wrapperを利用する。導入・build・releaseは[Feature contract](dev-container-feature.ja.md)、credential範囲・trust boundaryは[GitHub App認証](github-agent-identity.ja.md)と[Security](../SECURITY.ja.md)を正本とする。同一UID実行・CLI permissionはOS sandboxではない。別sessionの子孫停止は保証しない。Toolkit DevContainerでCodex 0.177.4のworkspace-write sandbox基本probeを実施し、workspace書込成功、workspace外と`.git`配下への書込拒否、network拒否を確認した。これは当該version・環境での証跡であり、他環境や実効Codex設定を保証しない。

### 承認・失敗時の扱い

信頼済みlocal filesystemのworkspace外に非公開state directoryを置き、固定policy、journal、lock、任意のSTOP latchを保持する。flock排他とatomic/fsync遷移で実行前にreserveする。POST前に投稿intentを永続化し、exact resultとbot identityで照合する。不明実行・投稿は後続を停止し、自動再試行・resetしない。

指定authorの未編集structured commentのみ、localのcomment ID下限以後かつpolicy/task期限内で受理する。repository、profile、exact HEAD、task identityを検査。priority 0〜100の降順、同値FIFO。stale・期限切れ・不正taskはreserve前に永続rejectし、再提出には新UUIDとcommentが必要。衝突・replayはjournalを迂回せず停止する。GitHub actorだけをOwner承認としない。

正規のtaskは人間可読Markdown。先頭に厳密なHTML comment `<!-- agent-dispatch-task/v3`、単一行flat JSON、`-->`、空行を置き、その後の本文だけをagentへの指示とする。metadataは `version` (3)、`task_id`、`repo`、`profile`、`base_sha`、`timeout_seconds`、`priority`、`expires_at`（branch scopeのみ `branch` を追加）。隠しprompt・追加delimiter・旧形式は受理しない。本文を含む全commentのdigestを保持し、author・権限・期限・exact SHA検査は維持する。通常commentは起動しない。新sessionは新規journal (v3) とする。旧sessionは証跡として保全し再利用しない。

```markdown
<!-- agent-dispatch-task/v3
{"version":3,"task_id":"6b90c027-ea3c-4b82-96d7-121220260010","repo":"OWNER/REPO","profile":"goal-readonly","base_sha":"0000000000000000000000000000000000000000","timeout_seconds":60,"priority":50,"expires_at":"2000-01-01T00:00:00Z"}
-->

## 🔍 Review the current implementation

**Goal:** Verify the implementation against its documented contract.

**Scope:** Read the implementation and tests; no edits.

**Acceptance:** Report findings, exact evidence, and remaining gaps.
```

（例は意図的に期限切れ。実行時は正しい値を指定する。）

### Profile

| Profile | 動作 | Local上限 |
|---|---|---|
| `goal-readonly`（既定） | Claude Goal、Read | 120秒 |
| `goal-validation` | 通常の制限付きprint、Read/Glob/Grepとlocal literal許可rule付きBash | `max_seconds` 1〜14400、`validation_commands` 1〜32 |

両profileでexact origin/HEAD、tracked/index差分・untracked pathを確認するが、ignored scratch・既存untracked内容は対象外。validationはEdit/Writeなし、許可validation commandをwrapperやredirectなしで個別実行する。Bashを公開する場合、Claude Codeは`dontAsk`でも組込み読み取り系commandを自動許可する。`--allowedTools`は排他的なshell command allowlistではない。Read/Glob/Grepを優先し、組込み読み取りはtask worktree内に限定するようagentへ指示するがOSによる強制ではない。[Claude Code read-only commands](https://code.claude.com/docs/en/permissions#read-only-commands)参照。信頼済み設定とvalidation commandが呼び出すcodeも信頼境界に含む。agent選択のshell呼出なしで固定commandを実行する場合は`command` profileを用いる。CLIのuser/project/managed設定・hookの実効監査は別途必要。readonlyはvalidation command不可。時間上限は明示local設定で変更可能。turn数は証跡として記録し、Dispatcherで制限しない。permission denialは `UNCERTAIN` / `PERMISSION_DENIED` と記録し、先行副作用なしとは見なさない。結果投稿・自動再試行なし。

## Operator workflow

以下は公開済みFeature 2.0.0のoperator commandを用いる。`agent-dispatcher --version` で導入済み実行ファイルを確認する。policy例は実行ファイルとversion一致し、意図的に期限切れplaceholderを含む。

```sh
agent-dispatcher policy-example goal-validation > policy.json
# repo、Issue、actor ID、comment下限、canonical workspace、
# executable、期限、local許可commandを編集する。
agent-dispatcher check-policy --state /absolute/new-state --policy policy.json
agent-dispatcher init --state /absolute/new-state --policy policy.json
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m
agent-dispatcher inspect --state /absolute/new-state
```

`check-policy`は静的policy検査に加え、合成dataによる有界scanner preflightを実行する。stateは作成せず、credential・CLI実効設定監査の代替ではない。`start`もtask受理前にscanner preflightを実行する。`init`は静的検査のみ。agent login・専用agent home不要のexact-head固定コマンドsessionには `policy-example command` を使い、意図的に期限切れのplaceholderを編集する。`start` は設定workspaceで既存App wrapper経由で実行し、fetch・worktree生成は行わない。既定はforeground実行。`start --detach` はbounded worktree session限定の明示detached起動で、readiness handshakeを行い、`status`/`inspect` 用のdetached lifecycle metadataを記録する。`stop` はlocalの永続STOP latchを設定する。remote cancelは未実装であり、detached descendantの停止も保証しない。必須policy fieldは `version` (2)、`repo`、`issue`、`author_id`、`publisher_id`、`after_comment_id`、`workspace` (絶対canonical root)、`claude` (絶対executable)、`expires_at` (RFC3339)、`publish_text` (boolean)、`claude_config_dir` (workspace外のcanonical private 0700 directory)。任意profile・上限は上記。`secret_scanner`は省略可で、同梱した絶対executableが既定（[Worker分離と送信前secret scan](#worker分離と送信前secret-scan)参照）。検証済みの非空bounded catalogが `command` profileのみで構成される場合、`claude` と `claude_config_dir` の両方を省略できる。片方でも指定する場合は両方が従来の検査を満たす必要がある。混在catalog・legacy policyでは両方必須。専用App identity、scanner、worktree、journalのgateは変更しない。

任意の `max_tasks` (1〜1000、0/省略は従来動作)で再起動をまたぐ永続reserve数を制限する。上限までPUBLISHEDでpolling終了。不明workは従来どおり停止または照合する。waitはpolling windowであり末尾で開始したtaskの強制終了期限ではない。policy期限は別途適用。waitなしのrunは1 taskまたは保留投稿1件まで。

`status --state ABS` はjournal metadata、`inspect --state ABS` はlock・期限・上限・件数を表示し、task/result本文は表示しない。lock unavailableはPID稼働の証明ではない。`stop --state ABS` は永続STOP latchを設定する。期限・停止・signalはprocess groupをcancelする。不明workからの復旧のためにstateをresetせず、証跡を保全する。

### 限定worktree session

任意の `approved_heads` に異なるexact local commit SHAを1〜32件、`max_tasks` を1〜32に設定する。既存workspaceはrepository anchorになり、現行HEADではなくcatalog内commitのみ受理する。reserveしたtaskごとにprivate state配下へ新規detached worktreeを作り、準備はtask期限に含め、workerはそのworkspaceで実行する。Git checkout hook・lazy fetchを無効化するが、信頼済みcheckout filter/configと同一UIDの制約は残る。remote fetch・force・reset・流用・自動cleanupなし。commit欠損・target path既存・不明準備は停止し、reserveと成果物を保全する。local catalogは固定で既存単一profile/command policyを利用し、このmodeで新SHAは別session承認が必要。

代替として `approved_branches`（exact branch名または末尾slashのnamespace prefixを1〜32、`approved_heads` と排他）と `max_tasks` 1〜32を指定できる。このmodeのtaskのみMarkdown envelopeに文字列 `branch` を1 field追加する。local scope内branchのGitHub refが要求exact SHAと一致することを検査し、reserve後に固定repoから既存App Git wrapperで当該branchだけを新規task refへfetch（Contents: read必須）、SHA照合後checkoutする。tag/prune/configured refspec mapping/FETCH_HEAD書込/URL rewrite/redirectなし。branch移動・取得失敗は証跡保全して停止。信頼済みlocal Git config/filter前提、任意refspec/remote URL・権限拡張・worker Git権限追加なし。目標構成の全体実現ではない。

### ローカル実行カタログ

限定worktree sessionでは任意の `profiles` に1〜32件のローカル名と明示 `mode`（`goal-readonly`、`goal-validation`、`goal-development`、`command`）およびmode別上限を定義できる。トップレベルの `profile`、`max_seconds`、`validation_commands`、`model`、`effort` との併用不可。既存taskの `profile` で名前を厳密に指定し、`inspect` は名前のみ表示する。`command` は `max_seconds` と信頼済み絶対実行ファイルを先頭とする固定 `argv` が必須で、可視本文は下記の固定validation形式のみ。Dispatcherによるremote引数置換・shell解釈なし。実行ファイルおよび呼び出すcheckout内コードはoperatorが信頼する必要がある。非zeroを含む通常終了は `COMMAND_EXITED` と明示 `exit_code`（成功判定ではない）。timeout・signal・出力上限超過・worktree driftはuncertain。argv/標準出力のdigest、byte数、標準出力末尾1024byteを記録し、stderr・全stdoutは保存しない。`publish_text` は安全な技術出力のみに明示許可する。任意 `source_path` は実task worktree内のcanonical directoryにPYTHONPATHを固定し、ambient PYTHONPATHの継承・変更を行わない。依存関係は自動導入せず、locked環境実行等の具体的コマンドをローカル承認する。任意env map・credential拡張なし。 固定コマンドにはambient `CLAUDE_CONFIG_DIR` と `CODEX_HOME` を渡さない。設定への依存を除くものであり、local承認済みcommandへの信頼や同一UIDのfilesystem accessを変更するものではない。

```markdown
## ▶️ Run validation

**Profile:** `PROFILE`

**Input:** `EXACT_SHA`

Execute the locally authorized fixed command. No remote arguments.
```

`collaboration_language: "ja"` の固定requestは下記と完全一致させる。

```markdown
## ▶️ 検証を実行

**プロファイル:** `PROFILE`

**入力:** `EXACT_SHA`

ローカルで許可された固定コマンドを実行する。リモート引数は指定しない。
```


### タスクコメントのリアクション

正式受理したtaskの元commentへDispatcher Appが `eyes`（永続reserve）、`rocket`（起動試行直前）、`hooray`（結果公開の確認済み。品質受入とは別）を付与する。非zero command結果、または受理後の不明な失敗で停止した場合は、sessionの権限が有効な範囲で成功の代わりに `confused` を付与する。リアクションは累積する補助的な履歴であり、欠落する場合がある。実行の承認・再実行には使用しない。通常comment・未受理commentには付与しない。各POSTは5秒上限、best effort、再試行なし。journal fieldや権限を追加せず、明示GET-only照合中およびSTOP/session期限後は書き込まない。失敗時はraw応答を出さずログに記録し、journal・live status・結果を正本とする。リアクションの時間は絶対期限に含む。実装goalには可視のtask見出しを使用し、固定command本文の厳密な形式は変更しない。

### 稼働状態付き限定session

限定worktree sessionでのみ `live_status: true` を設定できる（catalog例では有効）。private journalにrandom session IDと単一のbot作成・更新可能な `agent-dispatch-status/v2` commentを結び付ける。POST前に作成intentを永続化し、応答喪失はGETで照合し再POSTしない。人間可読な見出し・進捗表・次actionとhidden metadataを同じcommentに保持する。immutable task/resultとは別にphase、session/policy identity、heartbeat、最終queue poll成功時刻、その時点の候補数（検証済みqueue件数ではない）、取得可能な実行task/SHA、件数、最終結果comment IDを保持する。prompt・command・report本文は含めない。同じcommentを遷移時と5分間隔（長時間task中も）で更新する。task実行中は最終pollが古くてもよい。heartbeatが10分を超えたらstale/unknownとし、稼働や成功の証明としない。STOP/期限後はmetadataのみの最終状態更新を1回行えるが、新task権限は付与しない。状態更新失敗で新規実行を停止し、reserve済みの不明実行はuncertain、永続化済み結果は既存journal規則で復旧する。crash時はstaleになり得る。更新前にcomment identityを確認し、不一致・欠損・作成不明は再作成せず停止。remote cancel・自動detached起動は未実装（明示 `start --detach` は利用可能）。

idle pollも全comment snapshotと公開済みimmutable task/result証跡を照合するが、未処理task候補がある場合だけGit workspaceを検査する。待機間隔は30〜35秒、60〜65秒、以降120秒、実行後にreset。reserve前の読取失敗のみ制限付きbackoff、連続3回で停止。不明実行・result POSTの再試行なし。常駐採用前にconsumerでAPI token発行頻度・idle/active resourceを実測する。目標は明示opt-inのDevContainer内軽量daemonであり、新規server・DB service・Docker socketを追加しない。ChatGPTのactive turnによる証跡確認と任意の定期通知は受入判定とは別とする。

status writerはcancel可能なgateで直列化し、metadata accessはnetwork I/Oを待たない。task期限はstatus writer待機とstatus requestの双方に適用する。

### Worker分離と送信前secret scan

**Claude worker (S05)。** 各Claude起動はCLIのnative機構だけを使う。設定merge engineは持たず、blanket `--bare`も使わない（信頼済みrepositoryの指示とSkillも失われるため）。

| 制御 | 機構 | 種別 |
|---|---|---|
| 専用設定・認証 | `CLAUDE_CONFIG_DIR`をlocal `claude_config_dir`へ置換（ambient値は使わない）。operatorがそこで一度loginし、何もcopyしない | 起動で強制。内容はoperator信頼 |
| 設定source | `--setting-sources user,project`（`local`なし）。信頼済みcheckoutのCLAUDE.mdとSkillは維持 | 起動で強制 |
| Hookとproject MCP | `--settings`のinline `disableAllHooks: true`、`enableAllProjectMcpServers: false`（managed設定に従う） | 起動で強制 |
| MCP connector | `--mcp-config '{"mcpServers":{}}'`と`--strict-mcp-config`、inline `disableClaudeAiConnectors: true` | 起動で強制 |
| Tool | `--tools`許可list、`--allowedTools`、`--permission-mode dontAsk` | CLIが強制 |
| 実効結果 | CLIの`system`/`init`eventが`mcp_servers: []`、CLIがbuiltinと報告するpluginのみの配列、要求したtoolのみを1回だけ報告すること。違えば`CLAUDE_CONFIG_UNEXPECTED`でuncertain | 実行ごとの観測。version依存 |

専用homeには外部pluginを導入しない。init検査は空でない一意のname、`path: "builtin"`、`source`が`name + "@builtin"`と一致することを要求する。Claude Code 2.1.346の観測形式に基づき、builtin名を固定しない。検査はCLI終了後に行い、想定外の証跡では公開を停止するが、pluginの実行防止や外部pluginによるmarker偽装が不可能であることの証明ではない。CLIのplugin優先順位は独立に証明していない。Managed（policy階層）設定、`claude_config_dir`へ導入した内容、信頼済みproject指示はoperator信頼のままである。追加の組込みtoolを報告する、または`tools`/`mcp_servers`/`plugins`を省くCLI versionは、契約を意図して更新するまでfail closedする。Codexは変更なし: 専用`CODEX_HOME`、`--sandbox workspace-write`、`approval_policy="never"`、network無し。`CODEX_HOME`内のMCP/hook/plugin設定はoperator信頼。Claude Code 2.1.346で観測: 上記flagと設定keyはbinary内に存在する。旧flag構成の実print probeでは両markerを持つbuiltin 4件とMCP 0件を観測した。PR #72ではstrict MCP/settings flag構成の実workerが正常完了し、許可候補を公開した。保存記録にはraw init/terminal eventがなく、adapter gateの成功は独立したtranscriptではない。cloud connectorの明示無効化はその後追加したため、最終flagの実機確認は要確認。

**送信前secret scan (S06)。** 検出はGitleaks内蔵の既定ruleへ委譲し、Dispatcherは検出patternを持たない。固定versionは定数`gitleaksVersion`。Featureは固定版公式Linux release binaryを `/usr/local/lib/agent-dev/gitleaks` に同梱する（build時にarchitecture別archive SHA-256、install時にbundle checksumとversionを検証）。`secret_scanner`を省略すればその固定pathを使用し、consumer側追加導入は不要。明示導入した同じversionの信頼済み絶対pathも利用できるが、override失敗時にPATHや同梱版へfallbackしない。source開発・security CIでは同じ公式archiveを検証する `bash scripts/install-gitleaks.sh /absolute/private/bin` を利用できる。scannerは中立なfile名のprivate一時directoryに対して`gitleaks dir`を実行し、作業directoryは空、環境は最小（`GITLEAKS_*`なし）、`--config`なし、検出は`--exit-code 2`（Gitleaksのerror=exit 1と区別）、`--redact`と`--ignore-gitleaks-allow`を指定する。したがってrepositoryの`.gitleaks.toml`、baseline、ignore file、path allowlist、inline `gitleaks:allow`は検出を抑止できない。scanごとにversionが固定値と一致し、実行時に新規生成したcanaryを検出することを要求するため、不在・version不一致・rule無し・盲目のscannerはfail closedする。

対応する最初のremote変更の直前に検査する対象: (1) POSTされる結果/comment本文そのもの（`publish`でPOST前に再検査、recoveryを含む）、(2) 同じtaskが候補をpushする場合、そのcommit object、変更path一覧、単一commit差分（`base..candidate`、push対象SHAに束縛）の新規・変更blob全て。pushは結果POSTより前に起きるため、両方をpush前にscanする。対象外: 履歴、削除内容、local DB/CAS/PDF store、credential path、固定語彙のstatus comment、reaction。

実scannerを使う任意テスト（`TestRealGitleaksCanary`、`TestRealGitleaksCoupledPublication`）は、`AGENT_DISPATCHER_GITLEAKS`にpin済み実行ファイルを指定しない限りskipされる。例: `src/agent-dev/dispatcher-go`で`AGENT_DISPATCHER_GITLEAKS=/absolute/private/bin/gitleaks go test -run 'TestRealGitleaks' -v ./cmd/agent-dispatcher`。skipは合格ではなく残存ギャップとして扱う。coupledテストは、実scannerとlocalのfake PR remote、実行時生成のcanary（ログ出力もcommitもしない）で`runCycle`/`execute`を通す。cleanな候補とreportはpush・POSTがそれぞれ1回、候補blobのみ、またはreportのみにcanaryがある場合はpushもPOSTも行われず、候補refを保持し、固定の`SECRET_SCAN_FINDING`を記録し、journalにcanaryを残さないことを確認する。GitHubには接続せず、生成canary以外のrule網羅は対象外。

制限: 各入力は2 MiB以下（合計16 MiB、131入力）。有効なUTF-8 textでない、NULを含む、上限超過、symlink/submodule/非通常fileの内容は検査不能としてblockする（binaryやoversizeのbypassなし。そのような候補はOwner reviewが必要）。Scannerの失敗・timeout・出力超過・不完全実行もblockする。blockは永続化され（`UNCERTAIN`、`SECRET_SCAN_BLOCKED`、stage `SECRET_SCAN`、reason `SECRET_SCAN_FINDING|UNAVAILABLE|UNINSPECTABLE`）、commentもpushも行われず、報告本文はjournalに保存されず、local候補refは保持され、taskは再実行されない。Scannerの出力・一致内容・file名は取得も表示もしない。自動redaction、allowlist、bypassはない。このscanは偶発的露出を減らすが、secret不在の証明ではない。

### 実行証跡と受入

結果は `agent-dispatch-result/v3` の単一hidden metadataと可視Markdown。実行outcome、profile、入力SHA、exit/turn、candidate・PR、元task link、次の対応を表示し、実行と受入を区別する。既定はdigest・実行証跡のみ。 `publish_text` を明示有効化した場合だけ技術報告をMarkdownで表示する。raw resultのdigest (`result_sha256`) と可視本文全体のdigest (`display_sha256`) は別。HTML・mention・画像構文を無害化し、表示上限を超える部分は省略する。秘密/保護dataは投稿禁止（後述の範囲限定の送信前scanは偶発的露出を減らすが、不在の証明ではない）。metadataに報告本文は複製しない。immutable全commentとexact readbackを維持する。調整側のcontractは[受入・差し戻し](dispatcher-acceptance.ja.md)。

### 協働言語・実装担当

local `collaboration_language` は `ja` または `en`（省略時英語）、他値は拒否。可視status・result・固定command形式に適用し、agentにも同言語での協働・報告を指示する。識別子・source・log・証跡原文を保持し、モデルの遵守は保証しない。通常の議論・進捗・報告・GitHub `@codex review` はlocal workerを起動しない。承認済み投稿者による厳密な先頭task envelopeのみadmission対象。

named development profileの `agent` で `claude`（既定）または `codex` を選択。任意のliteral local `model`・`effort` はremote引数ではない。対応pairは導入CLIが決め、省略時CLI既定。resultには要求設定を記録するが、実model選択の独立確認ではない。固定command profileでは指定不可。部分policy例：

```json
{
  "collaboration_language": "ja",
  "profiles": {
    "develop-claude": {
      "mode": "goal-development", "agent": "claude",
      "model": "sonnet", "effort": "medium",
      "max_seconds": 900, "write_paths": ["src/"]
    },
    "develop-codex": {
      "mode": "goal-development", "agent": "codex",
      "model": "YOUR_APPROVED_CODEX_MODEL", "effort": "high",
      "max_seconds": 900, "write_paths": ["src/"],
      "codex_executable": "/absolute/codex",
      "codex_home": "/private/codex-home"
    }
  }
}
```

Codex実装は時間上限・明示write paths・信頼済み絶対実行ファイル・anchor外canonical private (0700) CODEX_HOME必須。validation_commands・argv・source_path不可。認証・設定・rules・plugin・hook・MCPを別途準備・監査しcredentialを複製しない。`codex exec --json --sandbox workspace-write --ephemeral -c 'approval_policy="never"' -c sandbox_workspace_write.network_access=false` に任意のliteral model/effort flagを追加し、stdinでtask promptを渡す。sandbox bypass・fallbackなし。未知/外部tool event・permission denialは停止し、完結terminal streamと成功workspace操作証跡を要求する。candidate captureは実delta・scopeを独立検査し、操作成功だけを編集成功・品質受入としない。local Codexは実装担当、独立reviewは公開PRのexact headをGitHub Codexで行う。Toolkit自身のDevContainerではbubblewrapのため外側Docker seccompを明示的に無効化するが、配布Featureの既定にはしない。リスクは[Security](../SECURITY.ja.md#authoring-boundary)参照。この構成での実sandbox動作は要検証。内部sandboxを維持し、起動できなければ停止する。

### Local development profile（opt-in）

限定named catalogで `mode: "goal-development"` を明示する。Claudeは `max_seconds` (1〜14400)、`write_paths` (1〜64、exact相対file pathまたは末尾slash付きdirectory prefix)、任意のlocal literal `validation_commands` (0〜32) を許可し、`agent` は省略または `claude`、`model` と `effort` は任意。Codexは `max_seconds` (1〜14400)、`write_paths` (1〜64)、任意の `model` と `effort` を許可し、`agent: "codex"`、`codex_executable`、private `codex_home` が必須。Codexでは `validation_commands`、`argv`、`source_path` は不可。named catalogはtop-level `profile`、`max_seconds`、`validation_commands`、`model`、`effort` と併用不可。Claudeは既存print/permission contractにEdit/Writeを追加し、Codexには別上限を適用する。scopeは実行後のexport検査であり予防filesystem sandboxではない。operatorが実効設定・信頼済みcommand、Git filter、codeを監査する。legacy top-level development modeなし。保護data・本番権限を使わない。workerはtask worktreeを受理SHAのdetached状態、実index不変で保持し、commit/push/ref変更しない。

CLI正常完了後、Dispatcherが観測したtracked/untracked変更をlocal scopeと照合（ignored untrackedはexport対象外）、regular fileに限定（128 file、各2 MiB、合計16 MiB、diff上限）、別temporary indexで対象pathのみstageし実delta検査、exact inputを唯一のparentとするcandidate commitを生成、`refs/agent-dispatcher/candidates/<task_id>` にcreate-only update-refとreadbackで保持する。固定local candidate identityはOwner/GitHub App identityではない。capture自体は元HEAD/index・anchor workspaceを意図的に変更しない。不明時もlocal object/worktree/refを保全、reset/replayしない。信頼済みGit設定・同一UID実行のため他副作用なしの証明ではない。[git commit-tree](https://git-scm.com/docs/git-commit-tree)・[git read-tree](https://git-scm.com/docs/git-read-tree)参照。

`DEVELOPMENT_READY` はcandidate SHA/tree/ref/diff digest/file件数をresultに含み、raw sourceやremote output SHAではない。`DEVELOPMENT_NO_CHANGE` はcandidateなし。受入判定ではない。capture失敗は不明として後続停止。既定captureはlocal-onlyでPR作成・patch伝送・新GitHub権限なし。下記の明示承認 `pr_publication` のみexact candidateの限定pushを許可し、それ以外はOwner明示のlocal確認/転送とする。release前に実agent/edit permission・candidate整合・resourceをconsumerで検証する。

candidate captureは特殊index flag・intent-to-addを拒否し、clean filter適用後の実stage blob type/sizeを検査、既存symbolic candidate refを拒否して非dereferenceで保持する。candidate namespaceに外部同時ref writerがいない前提であり、悪意ある同一UID processからの隔離ではない。

### 既存PRへの継続作業（opt-in）

原則1 Issue/work item・1 PR・1 remote作業branch。複数task UUID・local worktree/candidate refは内部証跡でありremote branchではない。coordinatorがbranch/PRを初回のみ作成または再利用する。承認済みbranch sessionでlocal `pr_publication` に `pr`、`branch`、`base`、named development `profiles` のallowlist を明示する。例: `{ "pr": 101, "branch": "feat/work", "base": "main", "profiles": ["develop-claude", "develop-codex"] }`。他のdevelopment taskはこのsessionで拒否。validationは通常の承認済みinput scopeを利用。default公開なし、Dispatcherによるremote branch/PR新規作成なし。Ownerは限定sessionを初回承認し、各advanceの承認を要求しない。

実行前・mutation前に既存open同一repository PR、exact head/base ref、default branch除外、server head SHAを確認する。candidate raw commitの唯一のparentがold SHAであることを検査。単一認証push前にold/new SHAの `ADVANCING` intentを永続化し、exact candidate SHAをbound branchへpush。Gitの明示 `--force-with-lease=<ref>:<old>` はold SHA preconditionに使用し、独立した唯一parent検査でfast-forwardのみ許容、履歴書換えは許可しない。設定済みpush optionと、既存App wrapperが付加する2つのexact SSH-only mapping（固定HTTPS公開URLにはmatchしない）以外のURL rewriteを拒否しhook/tag/recursive submodule/redirectを無効化。成功/応答消失時にexact PR/refをreadbackし意図したnew SHAのみ確認、その後 `pr_advance` 付きresultを投稿。不明/衝突/old状態では停止、復旧はGETのみでpush再試行なし。fallback branch・自動mergeなし。PR状態とref CASは単一atomic transactionではなくrepository ruleset・信頼済み排他的調整（同時close/retarget/mergeなし）が必要。opt-in前にApp Contents write / Issues write / Pull requests write / Metadata read・Git設定監査・実認証E2E確認が必要。導入による権限変更なし。既存PRの各exact new headをreviewし、独立変更は別work itemの明示判断とする。[Git push](https://git-scm.com/docs/git-push)参照。

### 既存PRのない新規開発（opt-in）

coordinatorが意図したinput SHAに通常の作業branchを1本だけ作成し、Ownerが同じ限定sessionを初回承認する。`pr_publication.pr: 0` とexact開始SHAの `bootstrap_head`（上記branch/base/profilesも指定）を設定。setup時にPR・dummy commit・task別branchは不要。最初の実質candidate advance前にbranchが開始SHAのまま、open PRなしを確認する。同じdurable expected-old push経路を利用しbootstrap resultは `pr_advance.pr: 0`。coordinatorが公開SHAを検証し承認済みbaseへ1つの実PRを作成する。以後のdevelopmentはPRがない間reservation前に待機し、最初の公開SHAでexact branchのopen同一repo PRを1件だけ発見、head/base照合し番号をprivate journalの `bound_pr` に永続固定する。固定policyは変更しない。後続advanceはそのPR番号のみ、close/drift/曖昧時に再探索・代替PR作成しない。no-change taskは初回advanceを消費しないが通常task上限を消費。不明pushは停止し再試行しない。DispatcherはPR自動作成をしない。初回branch/PRはcoordinatorが既存GitHub accessで管理する。repo write/read権限・実環境検証は引き続き明示前提。

### 準備予算と失敗診断

既定では従来通りtask timeoutは準備と実行を含む。限定worktree policyで `preparation_seconds`（1–300、未指定/0は従来挙動）を明示可能。PREPARING/RUNNING通知・branch取得・checkoutを別予算で行い、準備成功後に元の実行timeoutを開始する。絶対task/session期限・STOPは双方に適用しpublication/acceptance規則は変えない。不明実行時にprivate journalへ固定stage/reasonと経過msを保持（stderr、raw設定、任意error textなし）。観測した失敗段階であり根本原因の証明ではない。最終metadata通知全体の期限は独立90秒で、API一試行は最大45秒。transport-only status失敗後も同一bound commentを再確認して最終通知を1回試行できるが、sticky admission failureを解除しない。identity conflictは上書きしない。remote障害ではstale statusが残り得るためlocal証跡を正本とし、不明sessionのreset/replayは禁止。

### 通信の信頼性と照合復旧

API一試行は45秒上限。GETのみtimeout・CLI非ゼロ終了・不明process後に1回再試行できる。不正応答・identity conflictは停止し、POST/PATCH/pushを無条件に反復しない。結果投稿は独立240秒上限でsession期限・STOPを維持し、永続化した単一POST intentの後最大3回GETで正確な結果を確認する。結果未観測は未送信の証明ではない。元taskと既存published historyも照合する。PATCH応答消失は完全一致GETでのみ確認し、最終通知全体の独立期限は90秒（1試行45秒）。detached lifecycleにwrapper呼出回数・経過時間・固定分類の直近失敗・最終通知成否、journalに結果投稿失敗段階を保存する。wrapper回数はtoken発行・失効やHTTP回数の実測ではなく、CLI_EXITもHTTP status/認証原因の証明ではない。crash時には古いlifecycle/集計が残り得る。raw stderrは保存しない。Ownerが既存App wrapperで明示的に `agent-github-auth dispatcher -- /absolute/candidate reconcile --state /absolute/private-state` を実行すると、既存PUBLISHING intentのみGET照合し、task受付や書込再試行をせず、有効policy内の完全一致時のみjournal更新する。過去HALTED lifecycleは履歴として保持する。長いClaude read-only調査ではmax_seconds（1–14400）をローカル指定可能、未指定は120秒。tool追加やvalidation commandの許可はしない。全agent taskは時間・session期限・出力・認可で制限し、Dispatcherのturn上限は設けない。

### 公開権限の事前検証

PR公開なしでも認証済み起動時は対応するscope付きhelperとIssues write / Pull requests write / Metadata readのprobe成功を要求する。PR公開をopt-inした場合の起動時とpush直前はContents write、Pull requests write、Metadata read、Issues writeの限定scopeを要求する。導入済み認証helper `agent-github-auth permissions dispatcher publication-check`（または`api-comment`）は要求permissionとの完全一致を確認し、tokenを失効してから選択metadataのみを出力する。広いtokenへのfallbackなし。発行要求が拒否された場合はprobe失敗のみ確定し、特定permission不足の証明とはしない。固定transportのscopeは[Security](../SECURITY.ja.md)参照。候補binaryと全導入helperは同一候補/releaseから用意する。`check-policy` はofflineのまま静的policy検査と有界の合成scanner preflightを行う。公開repositoryのGET/fetch成功は認可の証明ではない。push失敗・不明時は固定診断分類（preflight、config、CLI exit、process不明）を保持する。stderr・token・推測したHTTP原因は保存せず、自動再実行しない。exact new SHAのreadbackは成功を確定するが、old SHAのみではpush未実行の証明にならない。
