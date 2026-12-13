# Dispatcher（Go v2、opt-in）

Owner判断により実運用前にGoで再実装した。旧Python実装と56 testは[8492bdf](https://github.com/vnzzzz/agentic-development-toolkit/tree/8492bdf833b456efd7226141bbfc2b9b8fe4f3b0)、実往復は[受入記録](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7643835406)に保持し、現行runtime・移行要件には含めない。旧Journalのreset・流用は禁止。v2は新しいtask/result markerとOwnerが新規作成するstate directoryを利用し、ローカル指定のcomment IDより後のv2 taskのみ対象とする。

Go executableは標準ライブラリのみを使用する。Linuxの単一process、既存Git/Claude/GitHub App wrapperを再利用し、DB service・SQLite依存なし。非公開のlocal directoryに固定policy、journal、lock、任意のSTOP latchを保持する。flockによる排他、同一directory内write・fsync・rename・directory fsyncで状態遷移を永続化する。起動前reserve、不明実行時は後続停止、POST前intentを記録しexact resultとbot identityをGETで照合、不明POSTは再試行しない。stateはflock/fsyncが機能する信頼済みlocal filesystemのworkspace外に置く。分散Journalではなく、state削除/resetは保護を失わせる。自動復旧やstop resetはない。

reserve前のstale HEAD、期限切れ、不正task bodyは許可authorのcomment ID・body digest・解析できたtask UUID・固定理由で永続的にrejectする。statusでmetadataのみ確認可能。再提出には新UUIDと新commentが必要で、拒否taskのresultは投稿しない。正常な後続taskは処理可能。transport identity不整合、拒否commentの変更、UUID重複、publisher result衝突、不明実行・投稿は引き続きfail-closedで停止する。state resetで回避しない。

既定の`goal-readonly`はread-only Claude Goal、6 turn/120秒上限、exact workspace origin/HEAD、tracked/index差分・untracked path確認、Agent環境変数のfilterを適用する。明示的に初期化したlocal policyでrepo/issue、author/publisher ID、期限、新規comment ID下限を許可する。priority 0〜100で降順、同値はFIFO。policyはOwner判断でありGitHub actorのみを承認としない。限定した最終結果は非公開Journalに保持し、statusには文面を表示しない。既定はresult digest・statusのみ投稿し、機密のない信頼済みrepoに対してOwnerが最終文面の投稿を明示有効化できる。secret scannerや敵対的同一UID code/hookの保護ではない。停止・期限・signalはprocess groupに作用し、別sessionの子孫停止を保証しない。自動起動なし。

source checkoutではgo.modの固定Go versionで`make dispatcher-build`を実行する。CIと既存手動Feature release workflowがCGO無効・strip済みLinux amd64/arm64 executableとSHA-256 checksumをFeatureに同梱する。consumer installはarchitectureを選択して同梱fileを検証し、Dispatcher用Go/Python runtimeは不要。CLIは agent-dispatcher init --state ABS --policy POLICY.json、agent-dispatcher status --state ABS、agent-github-auth dispatcher -- agent-dispatcher run --state ABS --wait 30m、agent-dispatcher stop --state ABS。waitはpolling windowであり末尾で開始したtaskの強制終了期限ではない。policy期限は別途適用する。waitなしは1 taskまたは保留投稿1件まで。policy JSONのfield: version=2, repo, issue, author_id, publisher_id, after_comment_id, workspace（絶対canonical root）, claude（絶対executable）, expires_at（RFC3339）, publish_text（boolean）。task commentはagent-dispatch/v2に改行し、version=2, task_id（UUID）, repo, profile=goal-readonly, base_sha, prompt, timeout_seconds, priority, expires_atのflat JSONを続ける。本番・破壊的操作は許可しない。

## 検証profile

明示的なlocal policyで`profile: "goal-validation"`、`max_seconds`（1〜14400）、`max_turns`（1〜200）、`validation_commands`（1〜32個のlocal literal command）を指定可能。remote taskはexact profileとlocal上限内timeoutが必須。ClaudeにはRead/Glob/Grep/Bashとliteral `Bash(command)` allow rule、dontAskを指定する。project/user/managed permissionやhookは別途作用し、独立したallowlist/sandboxではない。実効設定を確認した信頼済みworkspaceのみ利用し、広範なshell、credential、本番、保護評価を許可しない。Edit/Write toolなし、tracked/index/untracked path不変を確認するがignored scratchと既存untracked内容は対象外。検証は`/goal` prefixではなく通常の制限付きprint promptを使用する。adapterはローカル許可commandを提示し、要求されたliteral commandをwrapperやredirectなしで個別実行するよう指示する。CLI permissionは緩和しない。CLIがpermission denialを報告した場合は`UNCERTAIN`と診断outcome `PERMISSION_DENIED`を記録し、投稿・自動再試行を行わない。拒否は先行toolの副作用がない証明ではない。他の不明実行は`EXECUTION_UNCERTAIN`のまま。local policyがcommandを許可し、remoteから任意CLI flagを受け取らない。既定readonly profileではcommand・上限拡張不可。Feature 1.3.0でResearchiの限定readonly・validation往復を実証済み。

残りはローカル承認済みsession/task catalogの再利用、Codex、通常開発profile。無人運用・自動releaseの承認ではない。旧試作との互換layerは設けない。

[GitHub App認証](github-agent-identity.ja.md)、[セキュリティ](../SECURITY.ja.md)を参照してください。

## Operator workflow（次回release）

consumer側の実行ファイルだけでpolicy例を確認できる。
```sh
agent-dispatcher policy-example goal-validation > policy.json
# 期限切れのplaceholder、ID、workspace、commandを編集する。
agent-dispatcher check-policy --state /absolute/new-state --policy policy.json
agent-dispatcher init --state /absolute/new-state --policy policy.json
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m
agent-dispatcher inspect --state /absolute/new-state
```
checkは非変更のローカル検査で、credential・workspace監査の代替ではない。
startは設定済みworkspaceから既存App wrapperをforeground execする。fetchや
worktree生成、認証検査の回避はしない。任意の `max_tasks`（1〜1000、0/省略は
従来動作）は永続reserve数を制限する。全件PUBLISHEDでTASK_LIMIT_REACHEDとして
終了し、再起動でも上限を超えない。不明実行・投稿の停止/照合は従来どおり。
例は1 task、結果文面非公開。信頼済みprivate repoの通常報告はOwnerが明示的に
publish_textを許可できる。inspectはlock/期限/上限・件数のみを示し、本文は表示しない。
lock unavailableはPID稼働の証明ではない。自動起動・policy変更・state resetなし。
