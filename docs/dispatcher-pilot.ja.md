# Dispatcher

[English](dispatcher-pilot.md)

## 目的と範囲

[最上位の開発目的](development-purpose.ja.md)に従う。Dispatcherは任意の低resource・container-localのtask伝送/実行機構であり、開発の調整主体やOwnerの唯一の窓口ではない。consumer固有のcommand・依存関係・受入条件・data権限はconsumer repositoryまたはprivate local policyに置く。特定consumer依存、新規server・DB service・Docker socketは不要。[受入](dispatcher-acceptance.ja.md)に統合検証、[lifecycle](dispatcher-lifecycle.ja.md)にsession運用を記載する。

## 現行contract

この文書は当該source revisionのDispatcher（Feature 2.2.0までに追加した機能を含む）を説明する。source revisionはFeatureの公開済みを意味しない。`agent-dispatcher --version` で導入済みversionを確認し、旧versionは対応するsource revisionを参照する。従来の限定sessionは設定済み1 repository/Issueとexact workspace HEADに対応する。任意のmanaged supervisor（Feature 2.2.0以降）は、同一repository・workspace・App identity内でlocal登録した複数の有限grantを単一実行processで扱う。各grantは限定worktree policyのままであり、remoteからgrantを作成・延長しない（[managed supervisorの運用](dispatcher-lifecycle.ja.md)参照）。限定worktree sessionは固定local commit catalogまたは明示承認branch scopeを利用できる。限定worktree sessionでnamed execution profileを利用できる。Claude実装・同一PR公開は実機pilot証跡あり。新Codex実装と協働設定は新たな実機検証が必要。旧試作のjournalを再利用・resetしない。

DispatcherはLinux executableであり、既存Git・GitHub App wrapperと、任意のClaudeまたはCodex adapterを利用する。導入・build・releaseは[Feature contract](dev-container-feature.ja.md)、credential範囲・trust boundaryは[GitHub App認証](github-agent-identity.ja.md)と[Security](../SECURITY.ja.md)を正本とする。同一UID実行・CLI permissionはOS sandboxではない。別sessionの子孫停止は保証しない。導入環境でCodexのworkspace-write、`.git`保護、network制限の実効性を確認する。過去のprobeは他version・環境を保証しない。[Security](../SECURITY.ja.md#authoring-boundary)参照。

### 承認・失敗時の扱い

信頼済みlocal filesystemのworkspace外に非公開state directoryを置き、固定policy、journal、lock、任意のSTOP latchを保持する。flock排他とatomic/fsync遷移で実行前にreserveする。POST前に投稿intentを永続化し、exact resultとbot identityで照合する。不明実行・投稿は後続を停止し、自動再試行・resetしない。

指定authorの未編集structured commentのみ、localのcomment ID下限以後かつpolicy/task期限内で受理する。repository、profile、exact HEAD、task identityを検査。priority 0〜100の降順、同値FIFO。stale・期限切れ・不正taskはreserve前に永続rejectし、再提出には新UUIDとcommentが必要。衝突・replayはjournalを迂回せず停止する。GitHub actorだけをOwner承認としない。

正規のtaskは人間可読Markdown。先頭に厳密なHTML comment `<!-- agent-dispatch-task/v3`、単一行flat JSON、`-->`、空行を置き、その後の本文だけをagentへの指示とする。metadataは `version` (3)、`task_id`、`repo`、`profile`、`base_sha`、`timeout_seconds`、`priority`、`expires_at`（branch scopeのみ `branch` を追加）。`timeout_seconds` と `expires_at` は必須だが、local policyが `"execution_budget": "grant"` を設定する場合（`policy-example supervisor` とproject setupは設定済み）はそれぞれ省略してgrant予算を継承できる（[準備予算](#準備予算と失敗診断)参照）。隠しprompt・追加delimiter・旧形式は受理しない。本文を含む全commentのdigestを保持し、author・権限・期限・exact SHA検査は維持する。通常commentは起動しない。新sessionは新規journal (v3) とする。旧sessionは証跡として保全し再利用しない。

managed supervisor（Feature 2.2.0以降）では、同じv3 task metadataに `grant_id`（local登録時に割り当てた32文字の小文字16進ID）を1つ追加必須とする。対応grantのtaskだけを候補とし、taskからgrant付与・延長はできない。従来の限定sessionのschemaは維持する。resultのpolicy digestがimmutable grantを結び付け、保持したtask/comment identityでgrant間のreplayを防止する。[managed supervisorの運用](dispatcher-lifecycle.ja.md)参照。

```markdown
<!-- agent-dispatch-task/v3
{"version":3,"task_id":"6b90c027-ea3c-4b82-96d7-121220260010","repo":"OWNER/REPO","profile":"goal-readonly","base_sha":"0000000000000000000000000000000000000000","timeout_seconds":60,"priority":50,"expires_at":"2000-01-01T00:00:00Z"}
-->

## 🔍 Review the current implementation

**Goal:** Verify the implementation against its documented contract.

**Scope:** Read the implementation and tests; no edits.

**Acceptance:** Report findings, exact evidence, and remaining gaps.
```

（例は意図的に期限切れ。実行時は正しい値を指定する。例は従来形式で、grant予算では時間fieldを両方省略するか、より狭い値を指定する。）

### Profile

| Profile | 動作 | Local上限 |
|---|---|---|
| `goal-readonly`（既定） | Claude の非対話 print リクエスト、Read のみ、Goal ループなし | 120秒 |
| `goal-validation` | 通常の制限付きprint、Read/Glob/Grepとlocal literal許可rule付きBash | `max_seconds` 1〜14400、`validation_commands` 1〜32 |

両profileでexact origin/HEAD、tracked/index差分・untracked pathを確認するが、ignored scratch・既存untracked内容は対象外。validationはEdit/Writeなし、許可validation commandをwrapperやredirectなしで個別実行する。Bashを公開する場合、Claude Codeは`dontAsk`でも組込み読み取り系commandを自動許可する。`--allowedTools`は排他的なshell command allowlistではない。Read/Glob/Grepを優先し、組込み読み取りはtask worktree内に限定するようagentへ指示するがOSによる強制ではない。[Claude Code read-only commands](https://code.claude.com/docs/en/permissions#read-only-commands)参照。信頼済み設定とvalidation commandが呼び出すcodeも信頼境界に含む。agent選択のshell呼出なしで固定commandを実行する場合は`command` profileを用いる。CLIのuser/project/managed設定・hookの実効監査は別途必要。readonlyはvalidation command不可。時間上限は明示local設定で変更可能。turn数は証跡として記録し、Dispatcherで制限しない。permission denialは `UNCERTAIN` / `PERMISSION_DENIED` と記録し、先行副作用なしとは見なさない。localの診断は[権限拒否を診断する](dispatcher-lifecycle.ja.md#権限拒否を診断する)、確認付きの復旧は[権限拒否から復旧する](dispatcher-lifecycle.ja.md#権限拒否から復旧する)を参照。結果投稿・自動再試行なし。拒否の後に完了できるのは[候補の検証](#採用前に候補を検証するopt-in)を設定したprofileだけで、そこに示す条件を満たす場合に限る。

## Operator workflow

起動準備、stateの保存先、foreground/detached起動、確認・停止は[Dispatcherの起動と運用](dispatcher-lifecycle.ja.md)を正本とする。

## ローカルpolicyと実行条件

共通必須fieldは `version` (2)、`repo`、`issue`、`author_id`、`publisher_id`、`after_comment_id`、`workspace`（絶対canonical root）、`expires_at`（RFC3339）、`publish_text`（boolean）。

- `secret_scanner` は省略可。省略時は固定の同梱scannerを使う（[Worker分離と送信前secret scan](#worker分離と送信前secret-scan)）。
- 検証済みの非空bounded catalogが `command` のみの場合、`claude` と `claude_config_dir` を両方省略できる。片方でも指定すれば両方の検査が必要。混在catalog・legacy policyでは絶対executableとworkspace外のcanonical private 0700 directoryが必須。
- 専用App identity、scanner、journalのgateは必須。worktree sessionには追加制約を適用する。
- `max_tasks`（1〜1000、0/省略は上限なし）は再起動をまたぐ永続reserve数を制限する。bounded worktree sessionでは1〜32を必須とする。上限までPUBLISHEDでpolling終了。不明workは停止または照合する。

### 限定worktree session

任意の `approved_heads` に異なるexact local commit SHAを1〜32件、`max_tasks` を1〜32に設定する。既存workspaceはrepository anchorになり、現行HEADではなくcatalog内commitのみ受理する。reserveしたtaskごとにprivate state配下へ新規detached worktreeを作り、準備はtask期限に含める。個別のlocal準備予算は[準備予算と失敗診断](#準備予算と失敗診断)を参照する。workerはそのworkspaceで実行する。Git checkout hook・lazy fetchを無効化するが、信頼済みcheckout filter/configと同一UIDの制約は残る。remote fetch・force・reset・流用・自動cleanupなし。commit欠損・target path既存・不明準備は停止し、reserveと成果物を保全する。承認済みcommit catalogとlocal execution profileは固定し、このmodeで新SHAは別session承認が必要。

代替として `approved_branches`（exact branch名または末尾slashのnamespace prefixを1〜32、`approved_heads` と排他）と `max_tasks` 1〜32を指定できる。このmodeのtaskのみMarkdown envelopeに文字列 `branch` を1 field追加する。local scope内branchのGitHub refが要求exact SHAと一致することを検査し、reserve後に固定repoから既存App Git wrapperで当該branchだけを新規task refへfetch（Contents: read必須）、SHA照合後checkoutする。tag/prune/configured refspec mapping/FETCH_HEAD書込/URL rewrite/redirectなし。branch移動・取得失敗は証跡保全して停止。信頼済みlocal Git config/filter前提、任意refspec/remote URL・権限拡張・worker Git権限追加なし。

### ローカル実行カタログ

限定worktree sessionでは任意の `profiles` に1〜32件のローカル名と明示 `mode`（`goal-readonly`、`goal-validation`、`goal-development`、`command`）およびmode別上限を定義できる。トップレベルの `profile`、`max_seconds`、`validation_commands`、`model`、`effort` との併用不可。既存taskの `profile` で名前を厳密に指定し、`inspect` は名前のみ表示する。`command` は信頼済み絶対実行ファイルを先頭とする固定 `argv` が必須（従来policyでは `max_seconds` も必須）で、可視本文は下記の固定validation形式のみ。Dispatcherによるremote引数置換・shell解釈なし。実行ファイルおよび呼び出すcheckout内コードはoperatorが信頼する必要がある。非zeroを含む通常終了は `COMMAND_EXITED` と明示 `exit_code`（成功判定ではない）。timeout・signal・出力上限超過・worktree driftはuncertain。argv/標準出力のdigest、byte数、標準出力末尾1024byteを記録し、stderr・全stdoutは保存しない。`publish_text` は安全な技術出力のみに明示許可する。任意 `source_path` は実task worktree内のcanonical directoryにPYTHONPATHを固定し、ambient PYTHONPATHの継承・変更を行わない。依存関係は自動導入せず、locked環境実行等の具体的コマンドをローカル承認する。任意env map・credential拡張なし。 固定コマンドにはambient `CLAUDE_CONFIG_DIR` と `CODEX_HOME` を渡さない。設定への依存を除くものであり、local承認済みcommandへの信頼や同一UIDのfilesystem accessを変更するものではない。

named command profileは任意の `command_variants` に1〜32個のlocal名（catalog全体128個まで）とliteral argv suffix配列を指定できる。例: `"argv": ["/usr/bin/make"], "command_variants": {"fast": ["validate"], "full": ["test"]}`。共通実行ファイル・環境・時間上限・信頼設定を1profileにまとめる。catalogがあるtaskでは `command_variant` を必須とし、省略・未知名・非variant profileでの指定は拒否する。空配列は明示base-only選択として許可するがnullは不可。合成argvは32要素・各1024byteまで。remote名をargvに挿入せず、local承認済みsuffix全体を追加する。任意path・option・command・env・shell入力なし。可視固定command形式ではInputと末尾指示の間に `` **Variant:** `NAME` ``（日本語 `` **選択肢:** `NAME` ``）を同じ空行区切りで追加する。result metadata/報告に選択名を記載し、既存argv digestは実効argv全体を対象とする。名前はIssue公開情報として扱う。variantなしの既存profile・wire本文は変更しない。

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

受理済みtaskへの `eyes` は永続reserve、`rocket` は起動試行直前、`hooray` は結果公開確認（受入ではない）、`confused` は非zero終了、候補の検証不合格、または不明失敗を表す。リアクションは補助情報で、欠落しても承認・再実行の根拠にはならず、未受理commentには付与しない。期限付きbest effort書込で再試行せず、GET-only照合中・STOP/期限後は書き込まない。所要時間は期限に含む。journalと検証済み結果を正本とする。

### 稼働状態付き限定session

live status、heartbeat、pollingと失敗時の扱いは[Dispatcherの起動と運用](dispatcher-lifecycle.ja.md#稼働状態付き限定session)を参照。

### Worker分離と送信前secret scan

**Claude worker。** operatorが用意した専用 `claude_config_dir` を使い、credentialをcopyせず外部pluginも導入しない。CLIのnative制御で信頼済みproject指示・Skillを維持し、local設定を除外、hook・connector無効化を要求し、MCP・toolを制限して `dontAsk` を使う。このため一律の `--bare` は採用しない。Managed設定と専用homeの内容はoperator信頼のままである。

実行後、adapterは要求tool、MCP serverなし、CLIがbuiltinと報告したpluginのみを含むinit eventを1回要求する。欠損・想定外の証跡は `CLAUDE_CONFIG_UNEXPECTED` として公開を停止する。version依存の観測であり、plugin実行防止・由来証明・OS sandboxではない。CLIのplugin優先順位は独立に証明していない。[PR #72の証跡](https://github.com/vnzzzz/agentic-development-toolkit/pull/72) は最終cloud connector flagの実効性を証明せず、独立したraw init/terminal記録もない。関連変更後は全実効設定を実機で再確認する。正確なCLI組立てとplugin判定は[adapter実装](../src/agent-dev/dispatcher-go/cmd/agent-dispatcher)を正本とする。

Claude の実行失敗はローカル journal の理由コード、または live status の `EXECUTE_` に続く同じコードで確認する。`CLAUDE_START_FAILED` は起動失敗、`CLAUDE_CLI_EXIT` は通常終了時の非ゼロ終了コード、`CLAUDE_EVENT_INVALID` はイベント形式不正、`CLAUDE_RESULT_INVALID` は終端結果の欠落・位置不正・内容不正を示す。認証や利用上限が原因かどうかは判定できない。原因不明時は `FAILED` を維持する。実行は引き続き不確定として扱い、復旧には Owner の判断が必要となる。

この4種類の理由コードには `agent-dev` 2.12.0 以降が必要です。2.12.0 は旧版の journal を読み込めます。旧版は新しいコードを含む journal を拒否することがあります。復旧時は元の journal をそのまま保持し、対応版を使用してください。

**送信前secret scan。** 検出はGitleaks内蔵の既定ruleへ委譲し、Dispatcherはsecret検出を実装しない。Feature 2.1.0以降は固定版公式scannerを `/usr/local/lib/agent-dev/gitleaks` に同梱する（[Feature build・release](dev-container-feature.ja.md#release-workflow)参照）。`secret_scanner` 省略時は同梱版を使い、同じversionの信頼済み絶対executableも明示指定できる。fallbackは行わない。scanごとに固定versionと実行時生成の陽性対照を検証する。repository設定、baseline、ignore file、path allowlist、inline allow commentは検出を抑止できない。CLI flag、隔離環境、一時fileの実装は[secretscan.go](../src/agent-dev/dispatcher-go/cmd/agent-dispatcher/secretscan.go)を正本とする。

対応する最初のremote変更の直前に検査する対象: (1) POSTされる結果/comment本文そのもの（POST前に再検査、recoveryを含む）、(2) 同じtaskが候補をpushする場合、そのcommit object、変更path一覧、単一commit差分（`base..candidate`、push対象SHAに束縛）の新規・変更blob全て。pushは結果POSTより前に起きるため、両方をpush前にscanする。対象外: 履歴、削除内容、local DB/CAS/PDF store、credential path、固定語彙のstatus comment、reaction。

source検証では[開発・保守手順](dev-container-feature.ja.md#dispatcherの開発保守)の固定版実scannerテストを実行する。GitHubへ接続せず陽性・陰性対照と連動公開を検証する。skipは検証不足であり、全secret種別の検出を証明するものではない。

制限: 各入力は2 MiB以下（合計16 MiB、131入力）。有効なUTF-8 textでない、NULを含む、上限超過、symlink/submodule/非通常fileの内容は検査不能としてblockする（binaryやoversizeのbypassなし。そのような候補はOwner reviewが必要）。Scannerの失敗・timeout・出力超過・不完全実行もblockする。blockは永続化され（`UNCERTAIN`、`SECRET_SCAN_BLOCKED`、stage `SECRET_SCAN`、reason `SECRET_SCAN_FINDING|UNAVAILABLE|UNINSPECTABLE`）、commentもpushも行われず、報告本文はjournalに保存されず、local候補refは保持され、taskは再実行されない。Scannerの出力・一致内容・file名は取得も表示もしない。自動redaction、allowlist、bypassはない。このscanは偶発的露出を減らすが、secret不在の証明ではない。

### 実行証跡と受入

結果は `agent-dispatch-result/v3` の単一hidden metadataと可視Markdown。実行outcome、profile、入力SHA、exit/turn、candidate・PR、元task link、次の対応を表示し、実行と受入を区別する。既定はdigest・実行証跡のみ。 `publish_text` を明示有効化した場合だけ技術報告をMarkdownで表示する。raw resultのdigest (`result_sha256`) と可視本文全体のdigest (`display_sha256`) は別。HTML・mention・画像構文を無害化し、表示上限を超える部分は省略する。秘密/保護dataは投稿禁止（[範囲限定の送信前scan](#worker分離と送信前secret-scan)は偶発的露出を減らすが、不在の証明ではない）。metadataに報告本文は複製しない。immutable全commentとexact readbackを維持する。調整側のcontractは[受入・差し戻し](dispatcher-acceptance.ja.md)。

### 協働言語・実装担当

private stdout連携（限定persistent sessionかつ `publish_text: false` のみ）: 信頼済みcommand profileで `stdout_artifact_max_bytes`（1〜1048576）を明示すると、zero exitの全stdoutをjournal横のDispatcher管理0600 fileに保持する。result metadata `stdout_artifact` はSHA-256とbyte数のみで、file path・raw stdoutは公開しない。consumer command profileに `stdin_from_profiles: ["produce"]` を設定すると、taskに `artifact_task_id`（先行公開済みproducer UUID）と `artifact_sha256`（完全SHA-256）を必須とする。可視固定形式では末尾指示の前に成果物タスク・成果物SHA-256（英語 Artifact task / Artifact SHA-256）を追加する。同じgrant/session内の先行公開済みtaskかつlocal承認済みproducer profileのみ参照し、reserve前に実byteを再照合してstdinへ渡す。引数やpathとして扱わない。result metadata `artifact_input` に参照を結び付ける。非zero exitは再利用可能出力なし。欠損・改変はlaunchを阻止、実行後のsize超過・保持失敗はuncertain。自動再生成・削除・upload・grant越境・任意file選択なし。catalog全体でproducer profile参照は128件まで。grant/task上限で保持stdoutは1grant最大32 MiB（volume全体quotaではない）。終了したgrantの分も残るため、合計は[保持履歴](dispatcher-lifecycle.ja.md#稼働枠と保持履歴)とともに増える。digest/size公開とcommand信頼性を確認する。同一UID accessはOS隔離ではない。opt-in scope metadataはproducer上限・許可producer名のみ公開する。

file入出力を使うcommandでは `file_artifact_max_bytes`（同じ上限、stdout出力と排他）および/または `file_from_profiles`（stdin入力と排他）を設定できる。有効化した各方向について、全local認可済み実効argvに引数全体として `@artifact-output@` または `@artifact-input@` をそれぞれ1個だけ含める。Dispatcherはlocal定義slotのみをprivate task pathへ置換し、remote taskは従来と同じproducer UUID・digestを指定する（path指定不可）。出力は実行前に存在してはならず、正常終了したcommandは上限内のowner所有regular fileを生成する。symlink・hardlink・directory・FIFOは拒否する。出力はその場で0600にしてsyncし、公開前に再照合する。result `file_artifact` はSHA-256とbyte数のみ。入力はprivate検証済みcopyで、元producer実体は編集用に渡さない。private scratch/input copy・失敗時出力は確認用に保持する。検証済みfile入力copyは1grantあたり最大32 MiBを追加消費し得る。検証済みartifactのbyte上限はfilesystem quotaや信頼済みcommandの任意書込上限ではない。自動削除なし。同じgrant・digest-only・scope・scanner・replay制約を維持する。file path/拡張子とcommandの互換性はlocal確認する。slotは単一引数で、shellや任意template式ではない。

構造化検証診断: 信頼済み限定persistent command profileで `diagnostic_stdout: true` を明示できる。`publish_text: false` かつ再利用artifact出力なしを要求する。commandは単一JSON object（最大4096byte）を出力可能。例: `{"version":1,"stage":"DEPENDENCIES","reason":"DEPENDENCY_MISSING"}`。stageはSETUP・DEPENDENCIES・PRECONDITIONS・BUILD・TEST・VALIDATION・CLEANUP。reasonはOK（zero exitのみ）、DEPENDENCY_MISSING・PRECONDITION_FAILED・BUILD_FAILED・TEST_FAILED・VALIDATION_FAILED・OTHER_FAILURE（nonzero exitのみ）。任意のpassed/failedは0〜1000000の整数、OKではfailed非zero不可。追加field・重複key・自由文・pathは不可。resultはREPORTED・ABSENT・INVALIDと検証済み固定fieldを記録し、診断欠損/不正でも実終了codeを保持する。Dispatcherは原因を推測しない。このmodeではstdout digest/sizeと安全な診断projectionのみ保持し、raw stdout末尾・stderrは保持しない。公開scan・immutable証跡・timeout・不明副作用・再実行制約は維持する。明示scope公開で能力を表示する。非opt-in commandは従来どおり。互換commandを必要とし、任意tool出力の万能parserではない。

限定persistent sessionでは単一 `pr_publication` と排他的に、既存PR binding最大8件（profile参照合計32件）の `pr_publications` 配列を認可できる。各entryは従来のPR/branch/base/profiles契約を使用し、PR番号・branchは重複不可、正の既存PRまたは `pr: 0` と明示 `bootstrap_head` を持つbootstrap entryを指定する。taskのexact branchでlocal承認済みbindingを選択する。queue・期限・予約予算は共通で、広い読取認可branch内でもpublication catalog外のdevelopmentは拒否する。exact HEAD・expected-old・同一repo/open PR確認・secret scan・不変result/advance証跡を維持する。復旧時は保持advanceのbranchでbindingを選択しPR identityを照合する。任意scope公開は全bindingを表示する。静的catalog entryはref/PR作成、新work itemの認可、任意namespace書込を行わない。新work itemの委譲には後述の別fieldを明示設定する。同一grant内のprofile・artifact/data accessは共通信頼境界であり、異なるdata権限には別grantを使う。bootstrap branchごとに初回advance・永続PR番号を `bound_prs` で独立保持する。Coordinatorは初回advance公開後にPRを作成する。PR作成待ちは他の正規work itemを阻害しない。不明mutation時はgrant全体を停止する。単一binding・単一bootstrapは従来どおり。grant-renewは既存の静的publication bindingを移植しない。catalog policy記録後はdowngradeしない。

managed Supervisor grantでは `dynamic_work_items: {"base":"main","profiles":["develop"],"max_items":2}` を明示認可できる。有限の書込委譲で、明示した `pr_publications` catalogと混在可能（単一 `pr_publication` とは排他）。静的bindingと動的itemの予約枠を合わせて8件、task cap、profile参照32件の上限内とする。静的entryは新grantの動的namespaceと重複不可。taskのbranchからexact静的bindingまたは登録済み/新規動的itemを選択し、queue・task予算を共用する。itemの切替時に追加Owner操作は不要。baseはexact approved branch（`agent/` 配下不可）。初回taskはbranchに `agent/<grant-id>/<initial-task-uuid>`、`base_sha` に現在のexact base SHAを指定して投稿する。branchの事前作成は不要。Dispatcherはbase、PR履歴なし、branchが未作成またはそのSHAのままであることを検査し、開始SHAを永続登録してbootstrap契約を再利用する。未作成のbranchはbaseから読み取り、初回advanceの公開時に「存在しないこと」を条件とするleaseで作成する。taskが失敗した場合、remote branchは残らない。初回advance公開後にCoordinatorがPRを作成し、後続taskは登録branchに新規UUIDを使う。このnamespaceのdevelopment publication profileは委譲 `profiles`（各 `goal-development`）のみで、item登録・枠消費・branch advanceを行える。namespaceは承認branch scopeにも含まれるため、grant内の既存許可済みread-only・validation・command profileは既存の委譲branchを通常の入力として指定できるが、登録・item枠消費・push権限はない。その他のdevelopment profileや広い読取scope上のdevelopmentは拒否する。lifetime上限は1〜8件かつtask cap以下、item/profile参照合計32以下。Dispatcherが作成するrefは委譲branchだけで、remote policy変更、PR作成、merge、削除、任意namespace書込は行わない。公開後にbranchが消えた場合は停止する。transportはprivate policy/journalを再読込しexact永続advance intentを要求、予約前の正しいref identityかつPR履歴なしと確認できたSHA不一致はSTALE_DYNAMIC_START（詳細scopeなしはSTALE_HEAD）として拒否し、残件数内で現在baseの新規work item branch/UUIDを提出できる。登録済み開始SHAは不変でlifetime枠は消費したまま。read失敗・identity異常は停止し、初回push前のbase/branch再検査と予約後のfail-closedを維持する。ref/PR読取はatomicでなくbranch作成主体も証明できない。認可Coordinatorとrepo writerは信頼境界内。明示scope公開は委譲能力・登録/binding情報をscan後に表示する。認可拡張はlocal承認が必要。dynamic state保存後にdowngradeしない。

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

### 採用前に候補を検証する（opt-in）

2.16.0の後（未公開）で利用できます。Claudeのdevelopment profileに、Dispatcher自身が候補ごとに実行するlocalの `command` profileを1つ指定できます。編集と検証が分かれ、agentが使えるのはRead・Glob・Grep・Edit・Writeだけになります。shellはなく、commandの選択・変更・起動もできません。[setup](dispatcher-lifecycle.ja.md#検証付きの開発)で設定できます。

```json
"develop": {"mode": "goal-development", "write_paths": ["src/"],
            "verify_profile": "check", "verify_paths": ["Makefile", "ci/"]},
"check": {"mode": "command", "argv": ["/usr/bin/make", "validate"]}
```

| 項目 | 規則 |
| --- | --- |
| `verify_profile` | variantとartifactを使わない既存の `command` profile。`validation_commands` とは併用できず、Codexでは使えない |
| `verify_paths` | 必須。検証を定義するrepository内のfileまたはdirectoryを1〜64件。`write_paths` とは、どちらがどちらを含む形でも重複できない |

**実行内容。** 候補の取得後、Dispatcherは候補commitを新しいworktree `verify-<task_id>` にcheckoutし、承認済みのargvをshellなしで1回実行します。agentと検証はtaskの時間予算を共有し、検証側の `max_seconds` でさらに短くできます。実行前に、検証定義のpathがすべてcommit済みの通常fileで、入力commitと候補commitで同一であることを確認します。実行ファイルと、fileを指す絶対pathの引数は、agentの起動前・検証の直前・検証後で内容が同じでなければなりません。commandを起動する直前に、OwnerのSTOP、取消、taskとgrantの期限をもう一度確認します。いずれかに該当すれば、commandを起動しません。

| 結果 | 状態 | 扱い |
| --- | --- | --- |
| 終了code 0、checkoutの変更なし | `PASSED` | `DEVELOPMENT_READY`。既存のscanと公開条件を適用する |
| 終了codeが0以外 | `FAILED` | `DEVELOPMENT_VERIFICATION_FAILED` |
| 正常終了したが、checkoutのtrackedまたはuntracked fileが変わった | `INPUT_CHANGED` | 終了code 0でも `DEVELOPMENT_VERIFICATION_FAILED`。Gitが無視するfileは対象外 |
| 実行せず。検証定義のpath、または検証側の `source_path` がない、または通常のfile・directoryでない | `DEFINITION_UNAVAILABLE` | `DEVELOPMENT_VERIFICATION_FAILED` |
| timeout、signal、processの残存、出力超過、command fileの変更、task worktree・候補・HEADの変更 | なし | `UNCERTAIN`。すべての受付を止める |
| 実行前または実行中のSTOP、取消、期限切れ | なし | `UNCERTAIN`。pushも投稿もしない |

`DEVELOPMENT_VERIFICATION_FAILED` は確定した結果です。pushも再実行もせず、結果だけを投稿します。候補refと2つのworktreeはlocalに残り、taskが使った予算は戻りません。後続のtaskと自動発行は続きます。結果に含めるのは、状態、終了code、argvと検証定義のdigest、検証側が `diagnostic_stdout` を設定していれば固定形式の診断です。command、その出力、検証定義のpathは公開しません。

**拒否された要求。** `verify_profile` を持つprofileでは、権限拒否だけを理由に停止しなくなります。影響が限定されていると扱うのは、CLIのevent streamで次をすべて確認できた場合だけです。それ以外は従来どおり `UNCERTAIN` / `PERMISSION_DENIED` です。

- CLIが終了code 0で終わり、想定どおりのtool構成を報告し、正常な成功の結果eventで終わっている。
- すべてのtool要求に応答がちょうど1つある。拒否された各要求は、IDとtool名が一致する要求に対応し、その応答がerrorである。
- sessionにないtoolへの要求は、それぞれが上記の拒否された要求に含まれる。同じsessionに別の拒否があっても、その要求自身が `permission_denials` になければ、errorの応答だけでは実行されなかったとは判断しない。
- 実行された要求はRead・Glob・Grep・Edit・Writeだけである。EditとWriteのpathは、task worktreeと `write_paths` の中にあり、途中にsymlinkがない。
- Dispatcherが知らない種類のeventや内容がない。受け入れる `system` eventは `init` だけで、hookなど他のsubtypeがあれば停止する。内容のないmessageやtoolの応答があっても停止する。
- 通常の規則で候補を取得できた。

toolの分類、終了code、agentの自己申告だけでは判断しません。拒否は、分類ごとの件数としてjournalと結果に残します。agentの報告本文は、拒否された入力を引用している可能性があるため、固定文に置き換えます。候補を採用するのは検証に合格した場合だけです。変更がなければ `DEVELOPMENT_NO_CHANGE` になります。

**証明の限界。**

- event streamはCLI自身の報告であり、OSによる観測ではありません。受け入れるevent形式は合成streamで試験したもので、実際のCLIではまだ確認していません。未知の形式は受け入れず、停止します。そのため、CLIが他の `system` eventを出す場合、その形式を確認して対応するまで、拒否のあったtaskは `UNCERTAIN` のままです。
- OS sandboxはありません。承認済みcommandはDispatcherと同じuser権限で動きます。通信や切り離されたprocessなど、検証用checkout・task worktree・候補の外への影響は検出しません。候補のcodeを実行させてよいcommandだけを承認してください。
- 保護するのは宣言したpathだけです。検証定義が、testなど `write_paths` 内のfileを読み込む、または実行する場合、agentはそのfileを変更できます。結果を左右するfileをすべて宣言し、差分を確認してください。
- 検証の合格は、このcommandがこのcommitで終了code 0を返したことを示します。受入ではありません。

旧versionの実行ファイルは、これらの項目を含むpolicy・journal・結果を拒否します。利用後はdowngradeしないでください。既存のgrantのpolicyは変わらず、古い `UNCERTAIN` recordの扱いも変わりません。

### 既存PRへの継続作業（opt-in）

原則1 Issue/work item・1 PR・1 remote作業branch。複数task UUID・local worktree/candidate refは内部証跡でありremote branchではない。coordinatorがbranch/PRを初回のみ作成または再利用する。承認済みbranch sessionでlocal `pr_publication` に `pr`、`branch`、`base`、named development `profiles` のallowlist を明示する。例: `{ "pr": 101, "branch": "feat/work", "base": "main", "profiles": ["develop-claude", "develop-codex"] }`。他のdevelopment taskはこのsessionで拒否。validationは通常の承認済みinput scopeを利用。default公開なし、Dispatcherによるremote branch/PR新規作成なし。Ownerは限定sessionを初回承認し、各advanceの承認を要求しない。

実行前・mutation前に既存open同一repository PR、exact head/base ref、default branch除外、server head SHAを確認する。candidate raw commitの唯一のparentがold SHAであることを検査。単一認証push前にold/new SHAの `ADVANCING` intentを永続化し、exact candidate SHAをbound branchへpush。Gitの明示 `--force-with-lease=<ref>:<old>` はold SHA preconditionに使用し、独立した唯一parent検査でfast-forwardのみ許容、履歴書換えは許可しない。設定済みpush optionと、既存App wrapperが付加する2つのexact SSH-only mapping（固定HTTPS公開URLにはmatchしない）以外のURL rewriteを拒否しhook/tag/recursive submodule/redirectを無効化。成功/応答消失時にexact PR/refをreadbackし意図したnew SHAのみ確認、その後 `pr_advance` 付きresultを投稿。不明/衝突/old状態では停止、復旧はGETのみでpush再試行なし。fallback branch・自動mergeなし。PR状態とref CASは単一atomic transactionではなくrepository ruleset・信頼済み排他的調整（同時close/retarget/mergeなし）が必要。opt-in前にApp Contents write / Issues write / Pull requests write / Metadata read・Git設定監査・実認証E2E確認が必要。導入による権限変更なし。既存PRの各exact new headをreviewし、独立変更は別work itemの明示判断とする。[Git push](https://git-scm.com/docs/git-push)参照。

### 既存PRのない新規開発（opt-in）

coordinatorが意図したinput SHAに通常の作業branchを1本だけ作成し、Ownerが同じ限定sessionを初回承認する。`pr_publication.pr: 0` とexact開始SHAの `bootstrap_head`（上記branch/base/profilesも指定）を設定。setup時にPR・dummy commit・task別branchは不要。最初の実質candidate advance前にbranchが開始SHAのまま、open PRなしを確認する。同じdurable expected-old push経路を利用しbootstrap resultは `pr_advance.pr: 0`。coordinatorが公開SHAを検証し承認済みbaseへ1つの実PRを作成する。以後のdevelopmentはPRがない間reservation前に待機し、最初の公開SHAでexact branchのopen同一repo PRを1件だけ発見、head/base照合し番号をprivate journalの `bound_pr` に永続固定する。固定policyは変更しない。後続advanceはそのPR番号のみ、close/drift/曖昧時に再探索・代替PR作成しない。no-change taskは初回advanceを消費しないが通常task上限を消費。不明pushは停止し再試行しない。DispatcherはPR自動作成をしない。初回branch/PRはcoordinatorが既存GitHub accessで管理する。repo write/read権限・実環境検証は引き続き明示前提。

### 準備予算と失敗診断

従来policy（`execution_budget` 未指定）のtask timeout必須・profile上限は維持する。新しい限定worktree policyでは `"execution_budget": "grant"` をlocalで明示できる（Feature 2.3.0以降）。このmodeではv3 task metadataの `timeout_seconds` と `expires_at` の一方または両方を省略するとlocal認可の残存期間を継承する。明示の正のtimeout（1–14400秒）や早い期限は範囲を狭める。明示timeout 0やgrantより遅い期限は切り詰めず拒否する。local `max_seconds` が正なら上限を維持し、task timeout省略時のworker予算にもなる。このopt-inでは全profileの `max_seconds` を省略（または0）可能。従来のread-only既定120秒と上記の必須上限は従来policyのみ。remoteからのgrant作成・延長、turn上限なし。準備は独立した既定120秒（local `preparation_seconds` 1–300で変更可能）、scan/advanceも独立300秒上限。結果公開前の各段階にtask/grant期限・STOPを適用する。既存の結果公開復旧・不明実行の規則は維持する。

従来policyの既定task timeoutは準備と実行を含む。限定worktree policyで `preparation_seconds`（1–300、未指定/0は従来挙動）を明示可能。PREPARING/RUNNING通知・branch取得・checkoutを別予算で行い、準備成功後に元の実行timeoutを開始する。絶対task/session期限・STOPは双方に適用しpublication/acceptance規則は変えない。不明実行時にprivate journalへ固定stage/reasonと経過msを保持（stderr、raw設定、任意error textなし）。観測した失敗段階であり根本原因の証明ではない。最終metadata通知全体の期限は独立90秒で、API一試行は最大45秒。transport-only status失敗後も同一bound commentを再確認して最終通知を1回試行できるが、sticky admission failureを解除しない。identity conflictは上書きしない。remote障害ではstale statusが残り得るためlocal証跡を正本とし、不明sessionのreset/replayは禁止。

### 通信の信頼性と照合復旧

API一試行は45秒上限。GETのみtimeout・CLI非ゼロ終了・不明process後に1回再試行できる。不正応答・identity conflictは停止し、POST/PATCH/pushを無条件に反復しない。結果投稿は独立240秒上限でsession期限・STOPを維持し、永続化した単一POST intentの後最大3回GETで正確な結果を確認する。結果未観測は未送信の証明ではない。元taskと既存published historyも照合する。PATCH応答消失は完全一致GETでのみ確認し、最終通知全体の独立期限は90秒（1試行45秒）。detached lifecycleにwrapper呼出回数・経過時間・固定分類の直近失敗・最終通知成否、journalに結果投稿失敗段階を保存する。wrapper回数はtoken発行・失効やHTTP回数の実測ではなく、CLI_EXITもHTTP status/認証原因の証明ではない。crash時には古いlifecycle/集計が残り得る。raw stderrは保存しない。Ownerが既存App wrapperで明示的に `agent-github-auth dispatcher -- /absolute/candidate reconcile --state /absolute/private-state` を実行すると、既存PUBLISHING intentのみGET照合し、task受付や書込再試行をせず、有効policy内の完全一致時のみjournal更新する。過去HALTED lifecycleは履歴として保持する。従来policyの長いClaude read-only調査ではmax_seconds（1–14400）をローカル指定可能、未指定は120秒。tool追加やvalidation commandの許可はしない。全agent taskは時間・session期限・出力・認可で制限し、Dispatcherのturn上限は設けない。

### 公開権限の事前検証

PR公開なしでも認証済み起動時は対応するscope付きhelperとIssues write / Pull requests write / Metadata readのprobe成功を要求する。PR公開をopt-inした場合の起動時とpush直前はContents write、Pull requests write、Metadata read、Issues writeの限定scopeを要求する。導入済み認証helper `agent-github-auth permissions dispatcher publication-check`（または`api-comment`）は要求permissionとの完全一致を確認し、tokenを失効してから選択metadataのみを出力する。広いtokenへのfallbackなし。発行要求が拒否された場合はprobe失敗のみ確定し、特定permission不足の証明とはしない。固定transportのscopeは[Security](../SECURITY.ja.md)参照。候補binaryと全導入helperは同一候補/releaseから用意する。`check-policy` はofflineのまま静的policy検査と有界の合成scanner preflightを行う。公開repositoryのGET/fetch成功は認可の証明ではない。push失敗・不明時は固定診断分類（preflight、config、CLI exit、process不明）を保持する。stderr・token・推測したHTTP原因は保存せず、自動再実行しない。exact new SHAのreadbackは成功を確定するが、old SHAのみではpush未実行の証明にならない。
