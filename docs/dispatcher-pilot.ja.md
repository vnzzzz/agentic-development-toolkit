# Dispatcher（Go v2 pilot、未release）

Owner判断により実運用前にGoで再実装した。旧Python実装と56 testは[8492bdf](https://github.com/vnzzzz/agentic-development-toolkit/tree/8492bdf833b456efd7226141bbfc2b9b8fe4f3b0)、実往復は[受入記録](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7643835406)に保持し、現行runtime・移行要件には含めない。旧Journalのreset・流用は禁止。v2は新しいtask/result markerとOwnerが新規作成するstate directoryを利用し、ローカル指定のcomment IDより後のv2 taskのみ対象とする。

Go executableは標準ライブラリのみを使用する。Linuxの単一process、既存Git/Claude/GitHub App wrapperを再利用し、DB service・SQLite依存なし。非公開のlocal directoryに固定policy、journal、lock、任意のSTOP latchを保持する。flockによる排他、同一directory内write・fsync・rename・directory fsyncで状態遷移を永続化する。起動前reserve、不明実行時は後続停止、POST前intentを記録しexact resultとbot identityをGETで照合、不明POSTは再試行しない。stateはflock/fsyncが機能する信頼済みlocal filesystemのworkspace外に置く。分散Journalではなく、state削除/resetは保護を失わせる。自動復旧やstop resetはない。

初期profileはread-only Claude Goal、6 turn/120秒上限、exact workspace origin/HEAD、tracked/index差分・untracked path確認、Agent環境変数のfilterを適用する。明示的に初期化したlocal policyでrepo/issue、author/publisher ID、期限、新規comment ID下限を許可する。priority 0〜100で降順、同値はFIFO。policyはOwner判断でありGitHub actorのみを承認としない。限定した最終結果は非公開Journalに保持し、statusには文面を表示しない。既定はresult digest・statusのみ投稿し、機密のない信頼済みrepoに対してOwnerが最終文面の投稿を明示有効化できる。secret scannerや敵対的同一UID code/hookの保護ではない。停止・期限・signalはprocess groupに作用し、別sessionの子孫停止を保証しない。自動起動なし。

source checkoutではgo.modの固定Go versionで`make dispatcher-build`を実行する。CIと既存手動Feature release workflowがCGO無効・strip済みLinux amd64/arm64 executableとSHA-256 checksumをFeatureに同梱する。consumer installはarchitectureを選択して同梱fileを検証し、Dispatcher用Go/Python runtimeは不要。CLIは agent-dispatcher init --state ABS --policy POLICY.json、agent-dispatcher status --state ABS、agent-github-auth dispatcher -- agent-dispatcher run --state ABS --wait 30m、agent-dispatcher stop --state ABS。waitはpolling windowであり末尾で開始したtaskの強制終了期限ではない。policy期限は別途適用する。waitなしは1 taskまたは保留投稿1件まで。policy JSONのfield: version=2, repo, issue, author_id, publisher_id, after_comment_id, workspace（絶対canonical root）, claude（絶対executable）, expires_at（RFC3339）, publish_text（boolean）。task commentはagent-dispatch/v2に改行し、version=2, task_id（UUID）, repo, profile=goal-readonly, base_sha, prompt, timeout_seconds, priority, expires_atのflat JSONを続ける。本番・破壊的操作は許可しない。

残りはexact-head Feature同梱・導入test、Go実機往復、通常開発profileとCodex、startup/idle RSS/CPU実測、release。旧試作との互換layerは設けない。この実装は実v2 policyやreleaseの承認ではない。

[GitHub App認証](github-agent-identity.ja.md)、[セキュリティ](../SECURITY.ja.md)を参照してください。
