# Dispatcherの起動と運用

[English](dispatcher-lifecycle.md)

Dispatcherは選択可能な開発手法であり、必須開発環境やhost管理serviceではない。Feature導入だけでは起動しない。foreground、手動CLI、CIは従来通り。consumerはprivate policy・project固有commandを管理する。承認・task/result・stateの仕様は[Dispatcher contract](dispatcher-pilot.ja.md)を参照。

## 起動準備と実行

固定command例・合成dataによるpreflightにはFeature 2.1.0以降が必要。公開済みversionは導入済み実行ファイルと対応するsource revisionを確認する。固定commandだけを実行する場合、agent loginや専用agent homeを用意せず、専用GitHub Appと固定scannerを使用できる。Agentを使用する場合は対応する専用設定・認証を監査する（[認証](github-agent-identity.ja.md)、[policy仕様](dispatcher-pilot.ja.md#ローカルpolicyと実行条件)）。

```sh
# workspace外の新規private directoryで実行し、既存policyを上書きしない。
umask 077
set -C
agent-dispatcher --version
agent-dispatcher policy-example command > policy.json
# 意図的に期限切れのplaceholderを実際の承認済み値に置換する。
# agent validationには policy-example goal-validation を使う。
agent-dispatcher check-policy --state /absolute/new-state --policy policy.json
agent-dispatcher init --state /absolute/new-state --policy policy.json
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m
agent-dispatcher inspect --state /absolute/new-state
```

- `check-policy` は静的検査と合成dataによる有界scanner preflightを行う。stateを作成せず、credential・CLI実効設定監査の代替ではない。`init` は静的検査のみ。
- `start` は設定workspaceで既存App wrapperを介して起動し、task受理前にscanner preflightを行う。起動そのものではfetch・worktree生成を行わない。
- 既定はforeground。有限task数と期限を明示承認した限定worktree sessionは `--detach` を選べる。waitはpolling windowであり末尾で開始したtaskの強制終了期限ではない。policy期限は別途適用。waitなしのrunは1 taskまたは保留投稿1件まで。
- `status` はjournal metadata、`inspect` は下記の状態を表示する。task/result本文は表示しない。Feature 2.2.0以降、`status` は元workspace・実行file・agent homeが存在しなくてもpolicy/journalの整合性を検査できる。履歴証跡であり実行可能性の証明ではない。

```sh
# 起動時の代替として明示的なdetached起動（初期化済みsession）
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m --detach
agent-dispatcher inspect --state /absolute/new-state
agent-dispatcher stop --state /absolute/new-state
```

`stop` は永続STOP latchを設定する。期限・停止・signalでprocess groupをcancelする。remote cancelは未実装で、detached descendantの停止も保証しない。

## Managed supervisor（Feature 2.2.0）

Feature 2.2.0以降は任意のmanaged supervisorを含む。supervisorは同一repository・workspace・App identity内の有限grantを切り替えながら、container/UID単位の単一実行processを維持する。下記の専用永続volumeを使う。grantは `state_storage: "persistent"` を指定した既存の限定worktree policyで、localで割り当てるID、policy digest、route、journalが実行を結び付ける。`live_status: true` で既存status commentにgrant IDを公開する。coordinatorは登録済みIssue/branch/profile scopeを再起動なしに切り替えられる。明示承認した共通の調整Issueで複数work itemを扱うこともできるが、PR公開scopeは別途必要。remoteからgrantを作成・延長しない。

```sh
# 初回local承認。実mount上の新規private rootを使用。
agent-dispatcher supervisor-init --state /absolute/supervisor --policy /private/first-policy.json
agent-dispatcher supervisor-start --state /absolute/supervisor --detach
agent-dispatcher supervisor-status --state /absolute/supervisor
# 明示的な追加local承認。process再起動不要。
agent-dispatcher grant-add --state /absolute/supervisor --policy /private/next-policy.json
```

初回のmanaged設定では `policy-example supervisor` でpersistent state・live status・grant lifetime budgetを含む期限切れのcatalogテンプレートを出力できる。初期化前にplaceholderをlocalで確認済みの値へ変更する。

### 再利用可能なproject設定と認可

`setup --interactive`、`authorize --interactive`、`summary`、`workspace` には `agent-dev` 2.12.0 以降が必要です。以下の例を使う前に `agent-dispatcher --version` で導入版を確認してください。各版の機能は、その版が公開され導入された後に利用できます。

| 機能 | 対応版 |
| --- | --- |
| `setup --interactive`、`authorize --interactive`、`summary`、全パスを一覧する `workspace`、`--json` の出力 | 2.12.0 |
| `workspace` の集約した通常表示と、パスごとの一覧を示す `--details`（[プロジェクトの保存先を確認する](#プロジェクトの保存先を確認する)） | 2.13.0 |
| `supervisor-status`・`summary` の `lifecycle.halt_cause`、`halt_review`、`lifecycle.transport.last_failure_at`（[停止原因](#稼働状態付き限定session)） | 2.13.0 |
| 対話確認での解決済みargvの表示、`setup`・`authorize` での同じIssueの有効grantの案内 | 2.13.0 |
| `summary`・`supervisor-status` の権限拒否の診断と `summary --details`（[権限拒否を診断する](#権限拒否を診断する)） | 2.13.0の後（未公開） |
| `recover`: 権限拒否で停止したgrantの退役とsupervisor復旧を、確認付きの1回の対話で行う（[権限拒否から復旧する](#権限拒否から復旧する)） | 2.13.0の後（未公開） |
| `setup --interactive`・`authorize --interactive` の短い `[y/N]` 確認（`recover` と同じ答え方） | 2.13.0の後（未公開） |
| `setup --verify-path`: Dispatcherによる候補の検証と、影響が限定された権限拒否の後の完了（[検証付きの開発](#検証付きの開発)） | 2.16.0の後（未公開） |

2.13.0の追加機能は、自動復旧、再試行、認可範囲を変えません。

consumer checkoutで専用state mount（後述）と既存認証ガイドに沿ったDispatcher App/keyを準備する。agent profileを利用する場合のみ専用Claude homeも用意する。CLIは既存App wrapperを自動利用し、credentialのコピーは行わない。`setup`・`authorize` はpreview・承認の各実行で専用mount・owner専用mode（0700）・checkout/App identityを確認する。setupは保存前に提案構成をscannerとAppのrepository実効権限で検査する。authorizeは保存済み構成でscanner・remote GitHub preflightを再実行し、既存の最新commentを下限とする。Supervisorは各grantの有効化時にscanner・App検査を再実行する。

最初に固定コマンドで検証する例。Issue番号・指示者のGitHub数値ID・ブランチ・検証コマンドを自分の環境に合わせる。実行範囲を確認して `Save this configuration? [y/N]` に答え、次に期限と上限を含む認可内容を確認して `Authorize up to 4 tasks on #42 until … UTC? [y/N]` に答える。例では2時間・最大4件。大文字小文字を問わず `y` または `yes` が承認で、Enter、`n`、入力終了、その他の入力はキャンセルして何も変更しない。`recover` も同じ答え方である。

```sh
agent-dispatcher setup --interactive --issue 42 --author 12345 --base main \
  --command-arg=/usr/bin/make --command-arg=validate
agent-dispatcher authorize --interactive --max-tasks 4 \
  --expires-at "$(date -u -d '+2 hours' +%Y-%m-%dT%H:%M:%SZ)"
agent-dispatcher summary
```

`--interactive` は入出力とも端末の場合にだけ使える。保存先は `--state ROOT`、`AGENT_DISPATCHER_STATE_ROOT`、標準rootの順に選ぶ。確認後に再検査し、内容が変われば拒否する。2つの確認は分離したままで、`setup` は設定を保存するだけ、`authorize` はgrantを追加するだけであり、それぞれ自分のプレビューと自分の答えの後に実行されるため、1回の `y` が両方を承認することはない。質問文は承認する内容（`authorize` では上限task数、Issue、期限）を繰り返すが、承認する範囲の全体はその上のプレビューが示す。2.12.0と2.13.0での答えは `save` と `authorize` という語を最後まで入力する形だった。2.13.0の後もこれらの語は、それぞれ自分のcommandに限って受け付けるため、既存の手順メモや習慣はそのまま使える。ただしpromptには表示しない。`summary` が起動を案内したら内容を確認して実行する。GitHubで稼働を確認し、認可されたIssueへ新しい[タスク](dispatcher-pilot.ja.md)を投稿する。

スクリプトでは `--interactive` を付けず、従来通り各プレビューと同じ引数に `--approve APPROVAL_SHA` を加えて再実行する。期限は同じ絶対時刻を使う。開発用には固定コマンドの代わりに `--claude-home /private/dispatcher-claude --write-path src/ --max-items 2 --publish-scope` を指定できる。読み取り専用なら書込先と件数の指定を省く。

既定state rootは `/var/lib/agentic-dev/dispatcher-state/supervisor`。非対話時に専用mount直下の独自rootを使う場合は両commandで `--state ROOT` を指定する。既存の放棄されていないgrantは `setup --state ROOT --from-grant ID` でpreview・承認し、profileの再入力を省略できる。静的PR bindingは再利用認可へ取り込まない。高度なprofile設定は既存private policy手順とimportを利用できる。

setupはSupervisor rootの隣にowner専用の再利用設定だけを保存し、grant登録やworker起動は行わない。設定変更時は再度setupし、変更前後の値を確認して承認する。authorizeは新しい有限期限/task上限と最新remote comment下限を使用し、保持journalを維持する。同じrouteに有効grantがある場合は拒否する。両previewの承認は提案値に結び付き、変更時は再承認が必要。設定表示はlocalのみとし、command引数にcredentialを含めない。consumer適用前に実機setup・rebuildを検証する。

対話確認では、`agent-dev` 2.12.0 はprofile名だけを表示する。argvは出力されたplan JSONで確認する。2.13.0以降の確認画面では、workerと同じ解決処理で各実行可能な直接commandを表示する。表示するのは実行ファイル、引数1つを1要素とするJSON配列のargv（shellなし）、およびその選択の結果に記録される `argv_sha256` である（file artifact slotはtaskごとに置換されるため、digestは表示しない）。named variantは各variantの完全なargvを表示する。variant名はsuffixを選ぶだけで、引数としては渡されない。最終行にはIssue statusでの公開範囲を示す。`publish_scope` 有効時はprofile名・mode・上限・variant名を公開し、実行ファイルとargvは公開しない。setupがcommandを拒否した場合は、profile名と直し方を表示する。絶対パスの実行ファイル（例: `command -v make` の出力）を最初の `--command-arg` に、各引数をそれぞれ別の `--command-arg` に指定する。修正後は再度setupする。修正前のpreviewへの承認では保存できない。

#### 検証付きの開発

2.16.0の後（未公開）で利用できます。次の設定では、agentはshellなしで `src/` を編集し、push前にDispatcherが候補ごとに `make validate` を実行します。

```sh
agent-dispatcher setup --interactive --issue 42 --author 12345 --base main \
  --claude-home /private/dispatcher-claude --write-path src/ --max-items 2 --publish-scope \
  --command-arg=/usr/bin/make --command-arg=validate \
  --verify-path Makefile --verify-path ci/
```

検証を定義するrepository内のfileまたはdirectoryごとに `--verify-path` を指定します。`--write-path` と `--command-arg` が必要で、書込先と重複するpathは拒否します。確認画面には、command、検証定義のpath、agentにshellがないことを表示します。`--verify-path` を付けなければ動作は変わらず、候補をDispatcherが検証しないことを確認画面に表示します。既存のgrantのpolicyは変わらないため、`setup` の後に新しいgrantを `authorize` してください。依存関係は導入しません。新しいcheckoutでそのまま動く検証が必要です。[契約と限界](dispatcher-pilot.ja.md#採用前に候補を検証するopt-in)も確認してください。

| 場面 | Ownerの操作数 |
| --- | --- |
| 最初の設定と認可 | 4（`setup`、`authorize`、`y` を2回） |
| 影響が限定された拒否（検証の合格・不合格とも） | 0 |
| 影響が不明な拒否で、変更が残っていない | 2（`recover` と `y`） |
| 影響が不明な拒否で変更が残っている、または検証の影響が不明 | [手動での判断](#権限拒否を診断する) |

これは確認手順の数え上げで、測定ではありません。`recover` が扱うのは `PERMISSION_DENIED` だけです。影響が不明な検証は `EXECUTION_UNCERTAIN` となり、常に手動での判断が必要です。

`DEVELOPMENT_VERIFICATION_FAILED` の後、変更はlocalのref `refs/agent-dispatcher/candidates/<task_id>` と `worktree-<task_id>` に残ります。`verify-<task_id>` はcommandを実行したcheckoutで、そこで自分で再実行できます。Dispatcherは何も引き継ぎません。続けるには、新しいUUIDで新しいtaskを投稿してください。検証した候補ごとにcheckoutが1つ増え、そのdisk使用量は `workspace` に表示されます。

#### 稼働中に別のgrantを追加する

稼働中のSupervisorは各task前にinventoryを読み直すため、新しく登録したgrantは再起動なしで使われる。登録時に書き込むのは新grantとinventoryだけで、既存grantのpolicy・journal・live statusは変わらない。新grantのIssueとprofileで選ぶ。

| 状況 | 操作 | 対応版 |
| --- | --- | --- |
| 別Issueで、`setup` optionで表せる範囲 | そのIssueで `setup --interactive` → `authorize --interactive` | 2.12.0以降 |
| 有効grantと同じIssue | `authorize` は拒否する。期限・task上限を待つか、終了させると判断した場合に限り `grant-revoke` で手動取消してから認可する。退役済みgrantは `grant-renew` で更新する | 2.12.0以降 |
| named variant・artifactなど高度なprofile、または2.12.0未満 | private policyを書き `grant-add`（直接登録）を使う | `grant-add`: 2.2.0以降。named variant・artifact: 下記参照 |

`grant-add` は2.2.0で導入されたが、policyで使えるprofile機能は版によって異なる。named command variant（`command_variants`）とfile artifactは2.4.0には無く、2.5.0時点のsourceには両方ある。2.2.0〜2.12.0のそれ以外の版は本書では確認しておらず、動作を保証しない。そのようなpolicyを書く前に `agent-dispatcher --version` とその版の文書を確認する。

別IssueでのOwner操作は、どの経路も同じ数え方（実行するcommand数＋承認のために入力する答えの数）で比べる。

| 経路 | command | 承認の入力 | 合計 |
| --- | --- | --- | --- |
| 通常 | 2（`setup`、`authorize`） | 2（`y`、`y`） | 4 |
| 最初の `setup` が、実行ファイルと引数を1つの `--command-arg` にしたため拒否された場合 | 3（拒否された `setup`、修正後の `setup`、`authorize`） | 2 | 5 |

拒否時は何も保存されず、承認も不要。承認操作はどちらの経路も2回で、2.12.0と同じであり、2.13.0で追加したcommand表示によって減ってはいない。2.13.0の後は、各承認が `y` の1文字になり、Enterを除く入力は合計2文字で、`save` と `authorize` の13文字から減る。`TestProjectSecondGrantWhileFirstActive` は、CLIと同じsetup・authorize・確認の関数を呼んでこの回数と文字数を確認する。CLI process、terminal、App wrapper、remote preflightは実行せず、2.12.0も実行していない。2.12.0の回数は、文書化された2段階の確認（`save` の後に `authorize`）からの推定であり、実測ではない。

通常経路:

```sh
agent-dispatcher setup --interactive --issue 43 --author 12345 --base main \
  --command-arg=/usr/bin/make --command-arg=validate
agent-dispatcher authorize --interactive --max-tasks 4 \
  --expires-at "$(date -u -d '+2 hours' +%Y-%m-%dT%H:%M:%SZ)"
```

setupが置き換えるのは保存済み設定で、grantではない。後で最初のIssueを再度認可する場合は、そのIssueで再度setupする。同じIssueの有効grantを `authorize` が拒否するのは2.12.0以降で、以下の案内は2.13.0で追加した。Issueに有効grantがある場合は、答えを求める前にsetup確認でその旨を表示する。authorizeのerrorは、そのgrant ID、何も変更していないこと、選択肢（期限・task上限を待つ、別Issueでsetupする、Ownerがgrantを終了させると判断した場合に限り手動で取消す）を示す。表示する `grant-revoke` commandでは、state rootを1つのshell引数として引用する。rootに制御文字が含まれる場合はcommandを省き、grant IDと選択肢は残す。Dispatcherがgrantを自動で取消すことはない。この判定は緩めない。

高度なprivate policyの場合:

```sh
agent-dispatcher grant-add --state ROOT --policy /private/next-policy.json
agent-dispatcher supervisor-status --state ROOT
```

`grant-add` にはpreviewも承認digestもなく、実行そのものが承認になる。実行前に、workspace外のowner専用policy fileを自分で確認する。確認項目は、Supervisorと同じ `repo`・`workspace`・`author_id`・`publisher_id`、`issue`、未来の `expires_at`、`max_tasks`、そのIssueの最新commentを下回らない `after_comment_id`、`publish_scope`、各profileの `argv` と `command_variants`。identity不一致、[稼働枠](#稼働枠と保持履歴)の空きなし、STOPは拒否し、新しい `GRANT_ID` を割り当てる。同じIssueの有効grantは拒否しない。2つのgrantが同じIssueを共有する場合、指示者は各taskに対象の `grant_id` を入れる必要がある。各grantは自分のIDを指定したtaskだけを受け付け、他は無視する。task UUIDとcomment identityはroot内の全保持grantで重複排除されるため、再利用したUUIDは二重実行されず拒否される。Supervisorは全grantを通して一度に1 taskだけ実行し、どれかのgrantに未解決recordがあれば全grantの受付を止める。意図的な重複でなければ、1 Issueにつき有効grantは1つにする。

### 承認した累計の範囲でgrantを自動発行する

既定では、grantごとにOwnerの承認が必要です。`authorize` に `--total-tasks` を付けると、有限の枠を一度だけ承認し、その範囲でSupervisorが後続の有限grantを発行します。2.14.0の後（未公開）で利用できます。

```sh
# 7日間で累計20タスク・新規作業6件。先に対象Issueのsetupを済ませる。
agent-dispatcher authorize --interactive --total-tasks 20 --total-items 6 \
  --expires-at "$(date -u -d '+7 days' +%Y-%m-%dT%H:%M:%SZ)"
```

| 上限 | 意味 |
| --- | --- |
| 認可範囲 | `setup` で保存した設定（Issue、coordinator、branch、profile、書込path、command）。task commentからは変更できない |
| `--expires-at` | 絶対期限。どのgrantもこれを超えない |
| `--total-tasks` | 発行する全grantで予約できるtaskの累計（1〜1024） |
| `--total-items` | 発行する全grantで登録できる新規work itemの累計。設定が新規work itemを委任する場合は必須 |
| `--max-tasks` | 任意のgrantごとのtask上限（1〜32）。既定は累計をwork item枠の補充回数で割った値（最大32） |
| `--grant-duration` | 任意の各grantの有効時間。既定は絶対期限までで、work itemを最も長く継続できる |

1回の承認で発行するgrantは、未使用で期限切れになるものも含めて最大32件です。指定したgrantごとの上限では累計が32件に収まらない場合は、承認を拒否します。期限切れやwork item枠の補充では、この最小件数より多く使うことがあります。終了していないgrantは、rootの[稼働枠](#稼働枠と保持履歴)32件も1件ずつ使います。以前の作業で保持しているgrantは、どちらの上限にも数えません。

grantは承認時に1件発行し、以後は最後に発行したgrantが期限切れ、task上限到達、または新規work item枠を使い切ったときに発行します。枠を使い切った場合、前のgrantは既存itemのために有効なままなので、同じIssueに有効なgrantが2件になり得ます。新規itemは最新のgrantへ、追加作業はそのitemを作ったgrantへ依頼してください。coordinatorは新しいgrant IDをそのlive status commentから読むため、`live_status` が必須です。

**予算の数え方。** 消費カウンタは持たず、保持しているjournalから計算します。各単位は「使用済み」（予約したtask、登録したitem）、まだ使えるgrantが「保持中」、「未発行」のいずれかです。割り当てるのは未発行分だけです。task上限に達した、または期限切れのgrantは未使用分を戻します。期限切れのgrantは先に恒久的に閉じるため、時計が戻っても同じ予算を二重には使えません。発行はinventory lockの下で、登録前に記録します。中断した発行は同じgrant IDで完了させます。新しいstate rootの最初のgrantの発行が中断した場合は、`authorize` を再実行してください。inventoryに未登録の `grant-<id>` directoryは、従来どおりOwnerの確認が必要です。発行の中断では残らなくなりました（[詳細](#稼働枠と保持履歴)）。

**継続中の作業は移りません。** 新しいgrantは独自の `agent/<grant-id>/` namespaceを持ち、終了したgrantのPRやbranchを進められません。その作業を続ける必要があれば下記の `grant-renew --continue-pr` を使います（この累計の外の別承認です）。grantごとの上限は、始めたwork itemを終えられる大きさにしてください。

**停止と一時停止。** `summary` は状態、絶対期限、使用済み・保持中・未発行の予算、直近の発行理由、Ownerの対応が必要な内容を表示します。

| 状態 | 原因と次の操作 |
| --- | --- |
| `OWNER_STOPPED` | `agent-dispatcher auto-stop --state ROOT`。発行済みgrantは各自の上限まで使える。commandは該当grantと `grant-revoke` を表示する |
| `GRANT_REVOKED` | 発行済みgrantが取消または放棄された（`recover` を含む）。確認して再認可する |
| `DEADLINE_REACHED`、`TASK_BUDGET_EXHAUSTED`、`WORK_ITEM_BUDGET_EXHAUSTED` | 追加するには再認可する |
| `APPROVAL_GRANT_LIMIT_REACHED` | この承認で32件を発行済み、または2.15.0での承認でrootが32件を保持している。追加するには再認可する |
| `ACTIVE_GRANT_LIMIT_REACHED` | 稼働枠32件をすべて使用中。grantが終了すると発行を続ける |
| `GRANT_CAPACITY_REACHED` | rootが8000件のgrantを保持している。履歴は削除しないため、このrootには追加できない |
| `SUPERVISOR_STOPPED`、`UNRESOLVED_HISTORY` | 一時停止。[State storageと再開](#state-storageと再開)に従う。何も自動解除しない |
| `CONFIGURATION_CHANGED` | 保存設定が承認時と異なる間は一時停止。元に戻すか再認可する |
| `MANUAL_GRANT_ACTIVE` | 同じIssueの別途認可したgrantが有効な間は待つ |

1つのstate rootに置ける枠は1つです。新しい枠を承認すると置き換わり、未発行の予算は破棄されます（previewに表示します）。発行済みgrantは各自の上限まで使え、新しい累計には含まれず、取り消しても新しい枠は停止しません（previewに一覧します）。その場合も、同じIssueに有効なgrantがないことが必要です。`--total-tasks` を付けない手動の `authorize` は累計に含めません。

**Ownerの操作。** 手動運用はgrantごとに `authorize` 1回と `y` 1回です。毎日のgrantを7日分なら14操作です。自動発行では、発行されるgrantの数にかかわらず同じ期間で2操作です。これは確認手順の数え上げで、所要時間の測定ではありません。

**互換性。** 枠はstate rootの `auto.json` に保存します。grant policy、journal、inventoryの形式は変わりません。自動発行に対応しないversionはこのfileを無視し、発行済みgrantは通常のgrantのままで、追加発行はしません。2.15.0より後の承認は発行件数の上限を `max_grants` に記録し、2.15.0はこれを不正として拒否します（[旧version](#稼働枠と保持履歴)を参照）。再upgrade後に再開させたくなければ、downgrade前に `auto-stop` を実行してください。upgrade後は、稼働中のSupervisorを再起動してから自動発行を使ってください。このfileは他のprivate stateと同じく他userからは保護されますが、同じuserで動くprocessからは保護されません。

### 起動・再接続の自動化（opt-in）

Dev Container起動・接続時に既存managed Supervisorを自動起動するには、consumerの `devcontainer.json` のcontainer環境で一度だけ明示設定する。

```json
"containerEnv": {
  "AGENT_DISPATCHER_AUTOSTART": "1",
  "AGENT_GITHUB_APP_STORAGE": "persistent"
}
```

本書の専用owner-private state mountと設定済みDispatcher Appを使用する。既定rootは `/var/lib/agentic-dev/dispatcher-state/supervisor`。独自rootではsetup/authorizeと同じ絶対pathを `AGENT_DISPATCHER_STATE_ROOT` に指定する。Featureの `postStartCommand`・`postAttachCommand` は非root remote userとして組み込み `supervisor-autostart` を呼び出し、opt-inなしでは何もしない。consumer側の別起動hookは不要。opt-inでgrantの作成や権限変更は行わない。同じrootでの `authorize` の承認成功時（対話式または `--approve`）も起動を要求し、稼働中Supervisorは後続のlocal承認済みgrantを再起動なしに受け付ける。opt-inなしでは `agent-dispatcher supervisor-start --state ROOT --detach` で明示起動する。`ROOT` はsetup/authorizeと同じ絶対path（独自設定しない場合は上記既定root）。

hookはmount・checkout・保持stateを確認し、既存の限定detached startup/lock/handshakeを再利用する。root lock保持中の再接続は二重起動しない。clean EXITEDからはgrant再認可なしで再起動可能で、期限切れ・失効grantは退役状態を維持する。mount・credential等の不足は起動診断として表示しIDE接続を妨げない。Feature 2.11.1以降のopt-in済みhookは中断後の古いACTIVEについて、既存のcontainer/root lockを取得でき、保持履歴が解決済みでowner STOPがない場合に限り復旧できる。従来の復旧監査に以前のlifecycleを保持し、認可変更・タスク再実行なしに通常の認証付き起動を要求する。STOP、STARTING/HALTED、不明履歴、lock競合は引き続き明示確認が必要で、手動起動の動作は変えない。標準start/attach hookでありshutdown hookやhost daemonではない。通常再起動の無人化を保証する前に実機でstop/rebuildを検証する。

既存PR publication bindingを持たない、解決済みかつ退役済みのgrant（動的な新規work itemの委譲を含む）の通常更新には、local preview・承認操作を利用する。policyのコピーやprocess再起動、remote accessは不要。

```sh
agent-dispatcher grant-renew --state ROOT --grant OLD_ID --expires-at RFC3339 --max-tasks 16
# scope、期限、上限とpreviewのapproval_sha256を確認する。
agent-dispatcher grant-renew --state ROOT --grant OLD_ID --expires-at RFC3339 --max-tasks 16 --approve APPROVAL_SHA
```

previewは新policy全体と元journalをsupervisorに結び付け、command引数・agent home・credentialは出力しない。変更は期限・task上限・comment下限のみ。既定の下限は同じrouteのlocal保持済みcomment IDの最大値で、`--after-comment-id` で明示的に引き上げられる。元grantは期限切れ・予算消化・明示失効のいずれかで、不明な副作用がないことを要求する。承認時はinventory lock下で計画を再検証し、同一policyの登録を拒否して新規grant IDを割り当てる。元grantと履歴は変更しない。動的work itemの委譲ではpreviewに委譲base・profile・item上限・元namespaceも表示する。新grantはこれらの制限を維持し（task上限はitem上限以上）、空のwork item登録と新しい `GRANT_ID` による `agent/<grant-id>/<initial-task-uuid>` で開始する。旧branch・PR binding・task UUID・journal recordは移植しない。既存PRの継続には後述の明示選択・承認、その他のscope変更には別の認可が必要。更新には稼働枠の空きが必要で、退役済みの元grantは枠を使わない。自動更新と履歴削除は行わない。

解決済み・退役済みgrantで作業中の既存PRを継続する場合、対象PRを明示選択する。

```sh
agent-dispatcher grant-renew --state ROOT --grant OLD_ID --expires-at RFC3339 --max-tasks 16 --continue-pr 123 --continue-pr 124
# 選択したPR、exact branch/base/profile/HEAD、承認digestを確認。
# 同じcommandに --approve APPROVAL_SHA を追加する。
```

選択対象は不変policyの既存PR bindingまたは永続binding済みbootstrap work item。既存Dispatcher Appで同一repositoryのopen PR、branch identity、現在のexact HEADを確認し、公開済みadvanceがある場合は最新保持HEADとの一致を要求する。未bindingのbootstrap itemは取り込まない。advance未公開の静的PRは観測HEADを承認に含める。選択bindingのみ元profile・baseのまま新grantのexact静的catalogに登録する。未選択work itemの書込認可や旧namespaceの委譲は引き継がない。新規動的itemは新namespaceと共通catalog上限を使用する。旧journalは変更しない。有効な別grantに同じPR/branchの認可がある場合は拒否する。remote確認はinventory lock外で実行し、登録前に退役状態・履歴・候補を再確認する。previewと承認の両方でremote確認を繰り返し、証跡変化時は再承認が必要。remoteのatomic transactionではなく通常のtask受理とpush leaseを維持する。Supervisor再起動やpolicy file編集は不要。

連携を簡素化するため、新しい限定persistent policyで `live_status: true` に加えて `publish_scope: true` を明示設定できる。status commentの構造化metadataに認可HEAD/branch、profile名・mode・実効timeout上限、grant budget方式、不変PR publication範囲を記載し、可読summaryも表示する。認可前にIssue閲覧者へ公開する値を確認する。起動時のstatus mutation前に新規公開情報をscanし、command引数・path・credential・promptは含めない。既存grantは変更せず、既定は無効で `publish_text` と独立する。scope付きcommentを公開したrouteで旧実行ファイルにdowngradeしない。snapshotは参考情報で、実際の受理はlocalの厳密な認可検査による。

日常の確認には `agent-dispatcher summary` を使う。次の操作に続き、対象のgrantごとに残りタスク数・profile・期限を表示する。メーターの塗りつぶしは**残りタスク数**を表す。上限が大きいときは10目盛りに縮め、併記する「残り／上限」には正確な数を示す。ほかのgrantは状態ごとに集計する。復旧コマンドには選択したrootを含め、実行は利用者に委ねる。ローカルの状態を示すもので、GitHubへの問い合わせや稼働確認は行わない。

rootは `--state ROOT`、`AGENT_DISPATCHER_STATE_ROOT`、標準rootの順に選ぶ。`--plain` または `NO_COLOR=1` で装飾を無効にできる。パイプや `TERM=dumb` でも装飾しない。`--details` は権限拒否の後に、開始commitと保全手順を追加する。`summary --json` は `supervisor-status --state ROOT` と同じ完全なJSONを返す。既存コマンドの出力は変わらない。

localの `supervisor-status` はgrantごとの `authorization_state`・`remaining_tasks`、rootの `eligible_grants`・`next_action` も表示する。policy本文を調べず期限切れ・失効・上限到達・実行中/不明履歴・STOP・通信待ちを区別できる。lock保持/取得不可やACTIVE snapshotはlivenessの証明ではない。次actionは案内であり承認ではない。不明履歴を確認してから復旧し、再実行/resetしない。

local復旧では `supervisor-status` が `next_action` に加え `recovery_advice` を表示する。対象grant・exact journal digest・該当command引数を示し、task/result本文は出力しない。lock保持中または取得不可なら復旧commandを提示しない。履歴解決済みのidle rootではstatusを確認後、明示的に `agent-dispatcher supervisor-recover --state ROOT --detach` を実行すれば復旧と通常起動を1回で要求できる。従来の `supervisor-recover` と同じSTOP復旧権限を要求し、起動失敗は別途報告して復旧済み状態を巻き戻さない。不明POST/push/status intentは既存 `supervisor-reconcile` が設定済みApp経由でreadbackし、既知READY resultはgrant有効時に別途明示 `supervisor-publish` が必要。不明実行を自動放棄・再実行しない。権限拒否で停止したtaskの理由は `REVIEW_PERMISSION_DENIAL`（[診断](#権限拒否を診断する)）。表示するcommandは確認付きの `recover` だけで、[ガイド付き復旧](#権限拒否から復旧する)が進められる場合に限る。revoke・abandon・復旧のcommandを単独では提示しない。必要時に既存revoke/abandon判断へ使うjournal digestを表示する。案内はsnapshotであり稼働証明・認可ではなく、各commandが従来の検査を再実行する。

`publish_scope: true` ではlive statusに直近5件までの受理拒否をcomment ID降順で表示する。認可authorによるroute特定可能かつ永続記録済みの拒否のみを対象とし、comment ID・有効な場合のtask UUID・固定理由codeを含める。新規公開projectionはscanして既存statusを更新し、拒否ごとのcommentは追加しない。拒否指示には予約・launchがない。編集・再利用せず、正常かつ認可範囲内の場合のみ契約を修正して新規UUID/commentを提出する。route不明envelope・別author・整合性衝突は通常の修正可能な拒否と分類しない。旧journalは読取可能だが新規理由code記録・projection公開後にdowngradeしない。

grantの期限切れ・失効・予算消化は当該grantの受理を停止するがsupervisor自体は終了しない。有効grantなしではlocal登録確認だけを行う。有限grant数・task上限・期限は認可の上限でありOSのCPU/RSS/disk quotaではない。

`grant-revoke --state ROOT --grant ID` は当該grantを永久停止し、`supervisor-stop --state ROOT` はsupervisorと全受理を停止する。`supervisor-status` は認可gate・lifecycle・lock・履歴metadataを表示しtask本文は出さない。不明recordはroot全体の新規受理を阻止する。設定workspaceの明示的App認証sessionで `supervisor-reconcile --state ROOT --grant ID` は既存status作成/POST/PR advance intentのreadbackのみを行い（元worker・scanner・agent homeは不要だが、設定workspaceとrepository-scoped App読取権限は必要）、`supervisor-publish` は有効grantの既存READY recordに限定した別の明示操作。worker起動やpush再試行は行わない。readbackで確定できない場合は証跡を維持し、grant失効とOwner review後に `grant-abandon --state ROOT --grant ID --journal-sha256 HASH` で対象journalを不明効果のまま退役させる。task identityは削除しない。`supervisor-recover --state ROOT` は排他lockと未確認の不明recordなしを要求し、旧lifecycleを記録してroot STOPを解除するだけでprocessを起動しない。

inventory、policy、journalは一体で保持する。欠落・未登録・不整合grant stateは実行を阻止する。1 rootの稼働枠は32件で、終了したgrantは枠とは別に履歴として保持する。journal/worktreeを自動archive・削除しない。replayや不明実行を迂回するroot交換は禁止。過去stateは証跡であり再認可ではない。

### 稼働枠と保持履歴

2.15.0より後に適用します。2.15.0までは、終了分も含めて1 rootに合計32件です。

| 上限 | 値 | 数える対象 |
| --- | --- | --- |
| 稼働枠 | 32 | まだ実行できるgrantと、未解決の作業があるgrant |
| 保持件数 | 8000 | これまでに登録したすべてのgrant。`inventory.json` は最大1 MiB |

grantは、task上限到達、取消、期限切れ、または確認後の放棄で枠を空けます。未解決の作業があるgrantは、期限切れや取消の後も、Ownerが解決するまで枠を使います。移動や削除は行いません。重複防止、予算、未解決履歴、成果物の参照は、引き続きすべての保持grantを対象とします。そのためdisk使用量は履歴とともに増えます。`agent-dispatcher workspace` で確認してください。

`summary` は常に両方の件数を表示します。`supervisor-status` では、稼働枠が `active_grants`・`grant_slots_remaining`・`grant_capacity`（32）、履歴が `retained_grants`・`retained_grant_capacity` です。`grant_slots_remaining` は稼働枠の空きだけを数えるため、履歴が増えても減らなくなりました。実際に今追加できる件数は `enrollable_grants` で、稼働枠の空きと、履歴に追加できる残り件数の小さい方です。例えば、稼働中のgrantがなく保持件数が7999件なら、空き枠は32件、追加できるのは1件です。8000件なら追加できません。履歴の残りの方が少ない場合、`summary` はその旨を1行追加します。`authorize` と `grant-renew` のpreviewは両方の値を表示します。どちらも容量だけを示し、STOP、未解決の作業、破損したstateがあれば登録できないことがあります。

**期限切れは取り消せません。** Supervisorと各登録処理は、枠や予算を再利用する前に、期限切れのgrantへSTOP markerを書き込みます。時計が戻っても復活しません。逆に、時計を誤って進めた場合、その時刻で期限切れになったgrantは、時計を直しても終了したままです。再認可してください。

**拒否と中断。** `grant-add`、`authorize`、`grant-renew`、自動発行のいずれも、何かを書き込む前に容量を確認します。新しいgrantは `enroll-<id>` として作成し、inventoryに記録してから `grant-<id>` に改名します。inventoryへの記録前は、grantは存在しません。残った `enroll-<id>` は何も許可せず、何も妨げません。記録後は、lockを取得してstateを読む次のcommandが改名を完了します。`enrollment not confirmed` と表示された場合、示されたgrantは登録済みか、登録された可能性があります。再実行の前に `summary` を確認してください。

**`authorize --total-tasks` の失敗。** どの場合に当たるかをerrorに示します。最初のgrantが確実に未登録なら、以前の自動発行の承認が有効なままです。以前の承認がなければ、自動発行は無効のままです。grantが登録済み、またはinventoryを読み戻せない場合は、新しい承認が有効なままで、以前の承認は復活しません。新しい承認はgrant IDを記録済みなので、そのgrantは新しい累計に含まれ、完了処理の対象もそのIDだけです。inventoryを読めない間は何も発行しません。`summary` を確認し、以後の発行を止めるには `auto-stop`、そのgrantを終了するには `grant-revoke` を使ってください。grantが登録済みで有効なら、`authorize` を再実行しても拒否します。

**破損したstate。** 欠落や不整合は、従来どおり実行と登録を止めます。`summary` と `supervisor-status` は、正常なgrantとともに、固定の理由とgrant IDを `state_issues` として示し、次の操作を `REVIEW_STATE_INTEGRITY` とします。`grant-revoke` と `supervisor-stop` は引き続き使え、他のgrantが正常である必要はありません。`inventory.json` が読めない場合、状態は表示できませんが、この2つは使えます。破損したfileは自分のbackupから復元してください。表示を消すために履歴を削除・編集しないでください。

**lockの競合。** commandはinventory lockを最大5秒待ちます。Supervisorは競合では停止せず、何も受け付けずに1秒ごとに再試行し、その間もSTOPに応じます。lockが保持され続ける場合、`summary` は `CHECK_INVENTORY_LOCK` を示します。lockを保持しているlocalのdispatcher commandを確認してください。`supervisor-stop` にこのlockは不要ですが、`grant-revoke` には必要です。

**繰り返しの読込。** 稼働中のSupervisorは、検証済みの終了grantを、resultやprofileを除いてメモリに保持します。起動のたび、grantが有効な間、そしてdirectory・policy・journal・STOP・放棄記録の実体、所有者、mode、サイズ、時刻のいずれかが変わったときは、そのgrantをすべて読み直します。他のcommandは常に全件を検証します。そのため、状態表示と起動の時間は、引き続き履歴とともに増えます。この変更の所要時間は未計測です。任意実行のtest `TestGrantHistoryScale`（`AGENT_DISPATCHER_SCALE=1`）で32〜1024件を計測できます。

**移行。** 不要です。既存のrootをそのまま読み込みます。upgrade後は、稼働中のSupervisorを再起動してください。2.15.0での承認は、保持合計32件という当時の上限のままで、拡大しません。それを超えて続けるには再認可してください。

**旧version。** 2.15.0までのversionは、保持grantが32件を超えるroot、または64 KiBを超えるinventoryを拒否します（`invalid supervisor inventory`）。2.15.0は `max_grants` を含む承認も拒否します。その場合、実行も状態表示もできませんが、`supervisor-stop` は使えます。履歴は壊れていません。そのrootでは新しいversionを再び使ってください。旧versionを動かすために、grantの削除、`inventory.json` の編集、新しいrootの作成をしないでください。downgrade後も動作させる必要がある場合は、先にSupervisorを停止し、`retained_grants` が32以下で、`max_grants` を含む `auto.json` がないことを確認してください。

## State storageと再開

Appの実設定に合うstorage modeを使用（例はpersistent）。

stateはworkspace外の信頼済みprivate filesystemに置き、rebuildをまたぐ永続化は明示選択したstorageで行う。local policyの `state_storage` は `volatile`（container-local、rebuild前に保全）または `persistent`（operatorが別途用意した専用mount）を選ぶ。省略はlegacy/unknown。宣言自体はmountやrebuild後の残存証明ではない。agent credential volumeにstateを置かない。永続化する場合はconsumer所有の専用volumeをprivate state親directoryに明示mountし、remote UID・0700で準備してその配下の新規state pathを使用する。volume追加・移行・削除・restartの自動化は行わない。実mountとrebuild後journalの残存を確認する。

例えばconsumerの既存 `mounts` 配列に次のentryを明示追加できる（Toolkit Featureの既定値には追加しない）。

```json
{"source":"agentic-dev-dispatcher-state-${devcontainerId}","target":"/var/lib/agentic-dev/dispatcher-state","type":"volume"}
```

mount準備後にoperatorが所有者・mode（remote UID・0700）を確認し、その配下の新規pathを `--state` に、private policyの `state_storage` を `"persistent"` に設定する。App storageとは独立した選択である。hostから実mountを確認すること。`/var/lib/agentic-dev` 配下というだけでは永続性の証拠にならない。既存journalへの上書きmountや暗黙移行は禁止。

### プロジェクトの保存先を確認する

`summary` と同じ supervisor root で `agent-dispatcher workspace` を実行します（`--state ROOT`、`--details`、`--plain`、`--json` を指定可能）。登録した Git の基点とローカルの supervisor 履歴を参照し、削除や Docker・GitHub への接続は行いません。実行ロックは確認時点の状態です。Git のロックは登録の保護を示します。履歴から公開済みの保持物、未解決、放棄済みを区別します。いずれも削除可否の判定には使えません。

容量はチェックアウトと supervisor ディレクトリ内の通常ファイルの論理バイト数をパス単位で集計します。Git 管理情報、シンボリックリンク、対象外の入れ子マウントは除きます。タスクの worktree、標準出力・ファイル成果物、各 worktree 直下の `.cache`、`.pytest_cache`、`.ruff_cache`、`.mypy_cache` は親と重複せず個別に計測します。成果物の存在だけを確認し、ダイジェストは検証しません。その他の Git 登録先は走査せず容量は — / null です。走査中の変更で結果が変わることがあります。隣接する設定ファイルやホストのキャッシュは集計外です。

通常表示は先頭にチェックアウトと state の場所・容量・再構築条件に加え、チェックアウト自身の Git の状態を示し（`locked` / `prunable` も隠れません）、続けて管理下の worktree、成果物、cache、Git 登録のみをまとめます。各まとまりには件数、既知の容量（整数バイトで合算後に KiB、MiB などで表示）、容量不明の件数を示し、既知の `0 B` と不明を混同しません。用途、Git の状態、再構築条件は値ごとに件数を示すため、未解決、放棄済み、Git の `locked` / `prunable`、再構築時の注意は集約後も区別され、行数はパスの件数に比例しません。`--details` は従来どおり各パスの正確なバイト数（未計測は —）と状態を一覧します。両方の表示が `--plain`、`NO_COLOR`、リダイレクトに対応します。`--json` の出力は `--details` の有無で変わらず、装飾や案内文を含みません。

2.12.0 の `workspace` は常に各パスを一覧し、`--details` はありません。集約した通常表示と、その一覧を保つ `--details` は 2.13.0 で追加しました。`--json` の出力はどちらの版でも同じです。

永続化の宣言とは別に、保存先ごとに再構築時の条件を確認します。`verify-remount` は同じマウントの再利用が必要、`volatile` はメモリ上、`at-risk` はコンテナのルートファイルシステム上、`unknown` は情報不足です。リンクした worktree の利用には元の Git 管理情報とパスの整合も必要です。

### 権限拒否を診断する

この節は、受付を止める拒否を対象とする。[候補の検証](dispatcher-pilot.ja.md#採用前に候補を検証するopt-in)を設定したprofileでは、影響が限定されていると確認できた拒否は結果として完了し、診断も復旧も必要ない。

Claude Code CLIの終端eventに拒否されたtool要求が記録されていると、CLIの終了codeが0でも、そのtaskは `UNCERTAIN` / `PERMISSION_DENIED` として記録される。終了codeが0以外の場合は従来どおり `CLAUDE_CLI_EXIT` に分類され、拒否の証跡は残らない。拒否は検証結果ではなく、拒否より前に何も実行されなかった証明でもない。他の未解決recordと同様に、Ownerが履歴を解決するまで受付は停止したままになる。idleなrootで `agent-dispatcher summary` を実行すると、既存のOwner判断の横に診断が表示され、`--details` を付けると保全手順が加わる。`summary --json` と `supervisor-status` は同じ固定項目を、理由 `REVIEW_PERMISSION_DENIAL` の `recovery_advice[].permission_denial` として返す。`--details` はJSONを変えない。

**拒否されたrequest。** journalには合計と固定分類ごとの件数を記録する。分類は `READ`（Read・Glob・Grep）、`EDIT`（Edit・Writeなど）、`SHELL`（Bash）、`WEB`、`MCP`、`UNKNOWN`。分類はtool名の完全一致で行い、該当しないものは入力から推測せず `UNKNOWN` とする。拒否の理由は記録も推測もしない。Codexの拒否されたcommandは最初の拒否でstream解析を止めるため、下限値（`partial`）として記録する。task worktreeの作成元になった開始commitも保持する。tool名・tool入力・command・path・diff・file名・credentialは保存も表示もせず、GitHubのstatusやresultにも追加しない。候補の検証の下で完了したtaskだけは、分類ごとの件数と開始commitをresultで公開する。

**task worktree。** snapshotを取るたびに読み取り専用で調べ、lock保持中は調べない。Gitは任意lockなしで実行し、作成・更新・削除をしない。表示するのは件数のみで、file名や内容は表示しない。

| 状態 | 意味 |
| --- | --- |
| `CHANGES_RETAINED` | HEADに開始commitにないcommitがある（`commits`）、HEADが開始commitのcommitを含まない（`behind`）、またはstaged・unstaged・untracked・unmerged（`unmerged`。merge、cherry-pick、rebaseの競合）のfileがある。indexとworktreeの両方で変更したfileは両方に数え、unmergedのpathはunmergedとしてだけ数える。 |
| `NO_CHANGES` | `commits`・`behind`・`staged`・`unstaged`・`untracked`・`unmerged` がすべて判明し、すべて0。ignored fileは別に数え、変更とは見なさない。 |
| `UNVERIFIABLE` | 実体のcheckoutではない（symlink、空directory、読めないGit metadata、timeout）、または件数が不明で、判明している件数に0でないものがない。不明な件数はJSONでは `null`、表示では `?` とし、`0` にしない。変更なしとは報告しない。 |
| `WORKSPACE_MISSING` | 期待される場所にworktree directoryが存在しない。 |

この証跡の導入前に書かれたjournalでは、toolの分類を「未記録」、commit件数を「不明」と表示する。開始commitは推測しないためである。staged・unstaged・untrackedの件数は引き続き表示する。

**未検証の変更を保全する。** 変更が残っている場合、`summary --details` はOwnerが実行する、既存のGitとtarのcommandを `&&` で連結した1つのshell commandを表示する。Dispatcherは実行せず、worktree・そのindex・refのいずれも変更しない。private（`0700`）な一時directoryを作り、変更が残っている層のartifactだけを書き出す。書き出すartifactは表示にも列挙する。

- `index.patch`: 開始commitからindexまで（`git diff --cached --binary`）。HEADのcommitとstagedの変更。
- `worktree.patch`: indexからworktreeまで（`git diff --binary`）。unstagedの変更。
- `untracked.list`、`untracked.tar`: ignoredでないuntracked file。
- `commits.bundle`: HEADにあり開始commitにないcommit（`git bundle create START..HEAD`）。

indexとworktreeを別の層にするのは、あるfileをstageした後でworktreeだけを元の内容へ戻した状態（`MM`）では、開始commitに対する1つのdiffが空になり、stageした内容が失われるためである。commandはpatchの形式も固定する（`--no-color`、`a/`・`b/` の接頭辞、`--unified=3`、`--no-renames`、`--no-ext-diff`、`--no-textconv`）ため、`diff.noprefix`、`color.diff=always`、`diff.context=0` などのGit設定は、`git apply` が復元できる内容を変えない。復元するには、開始commitのclean worktreeで `git apply --index index.patch`、続けて `git apply worktree.patch`（サイズ0のpatchは省く）を実行し、`untracked.tar` を展開する。bundleは `git bundle verify` で検証できる。連結したcommandは `mktemp` を含む最初の失敗で止まり、非0で終了し、すべての手順が成功した後にだけ `preserved in DIR` を表示する。失敗した実行は `TMPDIR` に不完全なdirectoryを残すことがあるため、使わない。containerを再構築する可能性がある場合は、`TMPDIR` ではなく永続的な場所を使う。

`commits` はHEADにあり開始commitにないcommitの数で、bundleに含めるのはそれだけである。HEADが開始commitより後ろにある（`behind` が正）場合、表示はHEADがそれらの開始commitを含まないことを示してHEADのidを出す。後ろへ戻っただけのHEADにはbundleする対象がないためbundleを提示せず、履歴が分岐している場合はHEAD自身のcommitだけをbundleする。patchは引き続き、開始commitを基準にしたindexとworktreeの内容を表す。使える開始commitがない場合（旧record、またはこのrepositoryでHEADと関係づけられないcommit）は、commit件数が不明になり、patchは `HEAD` と比較し、taskによるcommitは区別もbundleもできない。ignored file、`.git`、入れ子のrepositoryは保全しない。indexにunmergedのpathがある場合、`summary` は `unmerged` を表示して手動確認が必要であることを示し、保全commandを表示しない。patchは競合を表現できず、Dispatcherは競合を解決も退避もしない。cleanupの前に、worktreeを自分で確認して複製する。これらのfileはsecret scanされておらず未検証のため、共有前に確認する。

診断は何も解決しない。成功とは扱わず、taskの再実行・再試行、stage・commit・push、権限の拡張、grantの更新、別grantへの引き継ぎを行わない。受付停止は維持され、revoke後の `grant-abandon` や確認付きの [`recover`](#権限拒否から復旧する) を含む既存のOwner判断も変わらない。作業を続けるには、保全した変更を確認し、新しい認可の下で新しいtaskを投稿する。

この診断は公開済みの2.13.0には含まれない。旧versionが書いたjournalは読み込める。旧実行ファイルの厳格な読込は、新しい `permission_denial` recordを含むjournalを拒否することがある。回避のために履歴を削除・編集せず、そのrootでは新しいversionを使う。

### 権限拒否から復旧する

診断の後、1回のlocalな対話で、1つのgrantを退役させてsupervisorを復旧し、他の認可済み作業を再開できる。

```sh
agent-dispatcher recover [--state ROOT]
```

`ROOT` は `summary` と同様に `AGENT_DISPATCHER_STATE_ROOT` が既定値になる。このcommandは `grant-revoke`・`grant-abandon`・`supervisor-recover` を確認付きでまとめた近道である。権限も復旧規則も独自には追加せず、各手順は既存の操作と既存の検査をそのまま使う。

**適用できる場合。** `summary` が `recover` を表示する（`recovery_advice[].commands` にも載る）のは、`recover` が進められる場合だけである。次をすべて満たす必要がある。rootがidleでOwner STOPがない。未解決の履歴を持つgrantがちょうど1つ。そのgrantの未解決はただ1つで、`EXECUTE` 段階で `UNCERTAIN` / `PERMISSION_DENIED` と記録されたtask（未解決のstatusやpublicationのintent、`READY` のresultはない）。そのtaskを不明のまま退役させても、保持する履歴が整合している。task worktreeが `NO_CHANGES`。worktreeが存在しない場合（`WORKSPACE_MISSING`）は対象外で、中に残存した変更がないことを示せない。満たさない場合、`recover` は理由を表示し、何も変更せず、0以外で終了する。worktreeが `CHANGES_RETAINED`（unmergedを含む）の場合は、診断を表示して保全の案内（`summary --details`）で止まる。`WORKSPACE_MISSING` または `UNVERIFIABLE` の場合は、診断を表示して、worktreeを自分で確認し再作成しないよう案内して止まる。いずれの場合も `summary` は `recover` を表示しない。`recover` が扱わないすべての場合は、以下の手動手順が引き続きその経路になる。

**Ownerが確認する内容。** 対象のgrant・Issue・task、診断の拒否されたrequestの分類とworktreeの件数、taskの影響が不明であること、grantを永久にrevokeするため使われないまま失われる残りtask、再開する他の有効なgrant（Issue、残りtask、期限。なければ、なく、supervisorを起動しないこと）、そして手順の順序である。確認は `Proceed? [y/N]` で、承認になるのは `y` または `yes` だけ。Enter、入力の終了、その他の入力は何も変更せず取り消す。端末の入出力が必要なため、パイプ入力では承認できない。grant IDやjournal digestは入力せず、確認した内容に内部で結び付ける。

**実行する内容。** 承認後、`grant-abandon` と `supervisor-recover` が使うcontainer・root・grantのlockを取得し、状態を読み直して同じ判定を繰り返す。worktreeをlock保持中に調べるのはここだけで、同じ30秒の上限が適用される。Ownerが確認した内容（journalと拒否の証跡、worktreeの件数とHEAD、lifecycle、再開するgrant）が変わっていない場合だけ進む。差異、Owner STOP、lock保持、2つ目の未解決grant、他の `recover` に先を越された実行は、`nothing was changed` で取り消す。その後、順に実行する。grantのrevoke（`grant-revoke`）、taskを不明のまま退役（`grant-abandon`）、supervisorの復旧（`supervisor-recover`）、そして他に有効なgrantがある場合だけdetached起動の要求（`supervisor-start --detach`。`supervisor-recover --detach` が要求するものと同じ）。個別のcommandとして実行せず1回のlock保持で行うのは、明示的な `supervisor-recover` がOwner STOPを解除するためである。ガイド付き復旧は解除しない。STOPがあれば拒否し、状態を変える各手順（revoke、retire、recover、start）の直前にもSTOPを読み直す。確認の後に現れたSTOPは、その手順と以降のすべての手順を止め、そのまま残る。完了済みの手順は報告するだけで、元に戻さない。手順の実行中に設定されたSTOPは、その手順を終わらせ、次の手順は始めない。`recovery-*.json` の監査recordには、旧lifecycleと並んで `"guided": true` が入る。

**維持されるもの。** journalは書き換えず、task identityとworktreeも元のまま残る。拒否されたtaskは不明のまま退役（`ABANDONED_UNKNOWN`）され、無視はされず、再実行もされない。identityは予約されたままなので、同じtaskを再投稿しても、別のgrantへ投稿しても拒否される。再試行、認可、更新、拡張、別grantへの引き継ぎは行わず、放棄は明示的な `y` の後にだけ行う。

**途中で失敗した場合。** 完了した手順、失敗した手順、次のcommandを表示し、0以外で終了する。巻き戻しも再試行もしない。revokeまたはretireが失敗した場合は `recover` を再実行する（revoke済みのgrantは受け付ける）。Owner STOPが現れたため実行されなかった手順は、STOPを残したことを追加して報告する。起動を要求してエラーが返り、STOPが存在する場合は、起動は試行済みで成功は未確認と報告する。エラーの原因がSTOPであるとはしない。その間 `recover` は拒否するため、STOPが設定された理由を確認し、残りは既存のcommand（`grant-revoke`、`grant-abandon`、`supervisor-recover`の順）で完了する。STOPを解除するのはこの中では `supervisor-recover` だけで、復旧か起動だけが残っている場合は `supervisor-recover --state ROOT --detach` が両方を行う。復旧が失敗した場合は `summary` を確認してから `supervisor-recover --state ROOT --detach` を実行する（Owner STOPも解除される）。起動が失敗した場合は `supervisor-start --state ROOT --detach` を実行する。復旧は完了したまま残る。

**操作数。** どちらも `summary` から始める。

| | 手動の経路 | `recover` |
| --- | --- | --- |
| 診断後のcommand | 変更を伴う3つ: `grant-revoke`、`grant-abandon`、`supervisor-recover --detach` | 1つ |
| 手で写す値 | 2つ: grant IDとjournal digest（`summary --json` から） | 0 |
| 確認 | commandごとの確認はない | 対象・影響・再開範囲を見た後に1回 |
| lockと検査 | commandごとに別々に取得 | 1回の保持。その下で確認内容を再検査 |
| Owner STOP | `supervisor-recover` が解除 | 解除しない |

これは公開済みの2.13.0には含まれない。journalやpolicyのfieldは追加しない。新たに永続化されるのは復旧監査の `guided` flagだけで、旧実行ファイルは、手動で復旧したrootと同じようにこのrootを読める。

### 再開と照合復旧

detached起動は正のpolling window（最大24h）を必須とし、期限・task上限も適用する。STOP済み、期限切れ、上限到達、不明workありのsessionはdetached起動不可。保留・不明workの照合はforegroundのOwner確認とし、journalをresetしない。clean idle sessionは固定policyが有効な間のみ明示再起動できる。既存STARTING/ACTIVE/HALTED snapshotはclean shutdownの証明ではなく、detached再開を拒否する。必要に応じforegroundで確認・reconcileし、新たなdetached sessionは新規限定policyで開始する。lifecycle証跡を編集/resetしない。

## Detached起動と排他

この節は従来の限定sessionのdetached起動（`start --detach`）を対象とする。detached起動は独立Linux sessionを用い、排他lock、policy、不明workなし、用途別App認証、任意live statusのpreflightと起動元のack成功後にのみtaskを受理する。失敗・不明な起動はtaskを許可せず、所有subprocessのcleanupを試みるが全子孫終了は保証しない。detachedの限定sessionはpolicy期限・polling window・task上限に制限され、常駐supervisorにはならない。systemd、cron、PID指定cancel、Docker socket、自動restartも追加しない。上記「Managed supervisor（Feature 2.2.0）」節の任意のmanaged supervisorは明示的な初期化を要する別機構であり、service managerを導入せず、start/attach hookは前述「起動・再接続の自動化（opt-in）」の明示opt-in後にのみ動作する。孤児processを回収するcontainer initを利用する。

state lockに加え、同一container filesystem・実効UIDの固定private `/tmp/agent-dispatcher-<effective-uid>/lock` を使用し、異なるstate directoryからのDispatcher同時実行も拒否する。実行中にlockを削除しない。異なるUID・別 `/tmp` mountは対象外のため、consumerは単一の非特権dispatcher identityを使用する。

## Inspectと終了証跡

`inspect` は最終detached lifecycle metadata（STARTING/ACTIVE/EXITED/HALTED）、state/container lockのprobe、policy/journal件数、宣言storage（永続性未検証）、累積launch intent、観測済みadapter return、command exit件数、実行deadline失敗、観測済みadapter wall timeを表示する。

不明launch/exitは別集計し、legacy recordは不明のまま。detached終了metadataは取得可能なLinux Dispatcher自身のCPU時間・peak RSSを含むがworker tree全体ではない。`remaining_worker_processes` はnull（未検証）で、idle lock・終了snapshotは逸脱した子孫process不在の証明ではない。`policy_active` はSTOP・期限gateの状態であり、次taskの受理可否ではない。`task_limit_reached`、lifecycle、lockは別途確認する。特にcontainer異常終了後のmetadataは現時点の稼働証明ではない。

raw stdout/stderr logは保持せず、detached時のwrapper出力は破棄する。journalは永続実行証跡。preflight失敗時は一般化した起動errorとし、診断はforeground起動を利用する。handshakeはpreflight/ackを確認するもので無期限の稼働保証ではない。不明ackは盲目的再試行せずinspectする。STOPはsessionの永続latchで実行中も検査する。PID指定signal commandは公開しない。

異常終了・不明な副作用には、opt-inのlifecycle起動を使う場合も明示復旧が必要。worker tree全体のresource実測・remote cancelは未実装。consumer適用前に導入済みFeatureと実state mountを確認する。

## 稼働状態付き限定session

限定worktree sessionでのみ `live_status: true` を設定できる（catalog例では有効）。private journalにrandom session IDと単一のbot作成・更新可能な `agent-dispatch-status/v2` commentを結び付ける。POST前に作成intentを永続化し、応答喪失はGETで照合し再POSTしない。人間可読な見出し・進捗表・次actionとhidden metadataを同じcommentに保持する。immutable task/resultとは別にphase、session/policy identity、heartbeat、最終queue poll成功時刻、その時点の候補数（検証済みqueue件数ではない）、取得可能な実行task/SHA、件数、最終結果comment IDを保持する。prompt・command・report本文は含めない。同じcommentを遷移時と5分間隔（長時間task中も）で更新する。task実行中は最終pollが古くてもよい。heartbeatが10分を超えたらstale/unknownとし、稼働や成功の証明としない。STOP/期限後はmetadataのみの最終状態更新を1回行えるが、新task権限は付与しない。状態更新失敗で新規実行を保留または停止し（managed supervisorの限定的な読取復帰は下記）、reserve済みの不明実行はuncertain、永続化済み結果は既存journal規則で復旧する。crash時はstaleになり得る。更新前にcomment identityを確認し、不一致・欠損・作成不明は再作成せず停止。remote cancelは未実装で、限定sessionを自動起動することはない。

idle pollでもtask/resultのimmutable履歴を照合してから実行を許可する。idle時の負荷を抑えるためbackoffする。managed supervisorでは、reserve前またはIDLE/公開済みPUBLISHED statusのPATCH前に明示的に分類されたGET deadlineの場合、受理を保留し、同じprocess・lock・grant履歴のまま最大5分の指数backoffで読取を再試行する。待機中はlocalの `supervisor-status` に `lifecycle.read_recovery` を表示し、remote statusはstaleになり得る。新しいqueue snapshot、保持履歴、status identityの照合を通過してから実行を再開する。STOP・期限・失効・local整合性検査を維持する。退役grantの最終statusのGETがPATCH前にtimeoutし、以前の不明status更新がない場合はremote statusをstaleのまま残し、localに最終通知失敗を記録して他grantの認可を維持する。最終writeは再試行しない。他のpoll失敗は制限付き再試行または停止とし、従来sessionの連続3回制限は維持する。不明なmutation/worker効果、不正応答、identity不一致は自動復帰しない。不明実行・result POSTの再試行なし。常駐採用前にconsumerでAPI token発行頻度・idle/active resourceを実測する。ChatGPTのactive turnによる証跡確認と任意通知は受入とは別とする。

GET wrapperの各呼出しは `DEADLINE`・`CLI_EXIT`・`PROCESS_UNCERTAIN` の場合に1秒後1回だけ再試行する。上記の拡張読取復帰の対象は分類済みのGET `DEADLINE` のみ。GET `CLI_EXIT`（exit code 1を含む）はHTTP statusも一時障害も示さない。この1回の再試行後も失敗したqueue pollやtask再取得は既存の連続3回制限（local inventory読取失敗と共通）に数え、IDLE statusの更新前GETの失敗は即座に停止する。

2.13.0以降、managed supervisorが停止した場合、localの `supervisor-status`（および `summary --json`）は `lifecycle.halt_cause` に固定codeのみを記録する。実行を終了させた段階 `stage`（例: `POLL`、`TASK_FETCH`、status PATCH前の `STATUS_READ`、`STATUS_WRITE`、`STATUS_IDENTITY`、`INVENTORY`、`HISTORY`、`TASK`、`STARTUP`。後続のsource revisionは、予約前のpublication admissionに `ADMISSION`、その他のgrant cycle失敗に `CYCLE` を追加する。これらを知らないversionは、そのlifecycle記録を拒否する）、理由 `reason`（`CLI_EXIT`・`DEADLINE` などの通信理由、または `FAILED` などの固定code）、判明している場合は `method`・`exit_code`・live statusの `status_phase` を含む。原因は実行を終了させたerrorから取る。再試行で復旧済みの失敗や終了処理中の最終status通知では上書きしない。帰属できないerrorは `UNCLASSIFIED`・`UNKNOWN` と明示する。旧versionが記録したHALTED lifecycleには `halt_cause` がなく、旧履歴や `last_failure` から原因を推測しない。直近の通信失敗は別に `lifecycle.transport.last_failure`（2.12.0にもある）と `last_failure_at`（2.13.0で追加）で保持し、再試行で回復済みの場合もある。`halt_review` は確認事項の固定code（例: `CHECK_GITHUB_READ`、`CHECK_LIVE_STATUS`、`CHECK_LOCAL_STATE`、`CAUSE_NOT_RECORDED`）で、`summary` は既存の次の操作とともに原因・確認事項・直近の通信失敗を表示する。stderr、URL、引数、credential、task本文は記録せず、GitHub commentにも追加しない。正常終了では原因を記録しない。`supervisor-recover` は旧原因をrecovery監査に残し、現在のlifecycleから除く。原因は診断用であり、再試行・認可・STOP・失効・予約・実行・公開・自動復旧の意味は変えない。

既存の履歴はそのまま読み込めるため、保持する。2.13.0がこれらの診断情報を記録した後は、旧版の厳格な読込がlifecycleを拒否することがある。回避のために履歴を削除・編集せず、そのrootでは2.13.0以降を使う。

task期限はstatus更新の実行と待機の双方に適用する。
