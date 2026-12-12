# Dispatcher試作（未リリース）

手動承認付きの固定プロンプト検証であり、無人Dispatcherではありません。OwnerがGoal、優先順位、scope、レビュー、停止判断、最終受入を統括します。ChatGPTは委譲された作業を調整し、Claude/Codexは承認されたタスクを実行します。自動化するのは指示と結果の中継であり、Ownerの統括ではありません。

## 結果投稿の検証

成功したSmoke testのJournalをそのまま使用します。投稿のために初期化し直したり、Claudeを再実行したりしません。

Result PublisherにはClaude/Codexとは別の、`dispatcher` という専用GitHub App profileが必要です。検証用queue repositoryのみにAppをinstallし、Metadata read、Issues read/writeを付与します。Contents、Pull requests、Administration、Workflows、Actions write権限は不要です。既存の認証契約に従い秘密鍵をworkspace外に配置し、Agentと共有せず、個人PATを流用しません。

queue repositoryから既存認証launcherを利用します。

```bash
agent-github-auth status dispatcher
agent-github-auth dispatcher -- python3 src/agent-dev/dispatcher/result_publisher.py --help
```

元のtask ID、queue locator、固定base SHA、Journalパス、独立確認済みのpublisher bot user ID（数値）を指定します。`--approve-publication` は明示的な手動操作です。Publisherはinstallation scopeと元タスクとの紐付け、投稿されたコメントのactorを照合し、モデルの生出力を含まない限定的な結果を投稿します。実GitHub Appによる固定Smokeの結果投稿・再照合は2026-12-12に成功しました（[証跡](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7642749879)）。

Journalの隣に作成する排他的な投稿intentファイルは保持します。投稿成否が不明な場合はリモートを照合し、intentの削除やPOSTの自動再試行は行いません。既存の完全一致する結果との照合は可能ですが、不明状態での再投稿はしません。単一の信頼されたJournalパスの保護であり、分散workerやJournalの複製には対応しません。

## Ownerの許可・停止制御

**新規**固定Smokeタスクでは、信頼されたローカルoperatorが `owner_control.py init --control-dir ABS --task-id ID --approval-sha256 SHA --expires-at UTC` で非公開の制御directoryを作成し、`smoke_pilot.py run` に同じ `--control-dir ABS` を渡せます。許可は単一taskとtransport-bound承認digestに紐づき、期限切れ・欠落・不正な制御file・停止markerでfail-closedとなります。手動承認済み固定Smokeのinterfaceのみ任意指定とし、将来の実タスクadapterではOwner policyを必須とします。

Ownerは別の信頼されたterminalから `owner_control.py stop --control-dir ABS` を実行できます。予約・起動前および実行中に確認します（250ms polling目標であり、停止期限の保証ではありません）。予約後の停止はUNCERTAINと記録し、取消成功や自動rollbackとは扱いません。reset、resume、自動再試行は実装しません。permit・停止marker・Journalを保持してください。この制御確認のみを目的に固定Smokeを再実行せず、合成結合テストで検証します。

## MVP実行環境と信頼境界

既存consumer DevContainer内でDispatcherを1 processとして動かし、既存Claude Code/Codex CLI、project workspace、認証を利用します。追加container、Docker-in-Docker、Docker socket、host supervisor、別実行基盤は追加しません。別containerの合成隔離実験は成功しましたがMVP対象外です（[記録](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7643396634)）。

信頼された開発operatorとAgentが明示的に許可されたタスクを実行する前提であり、敵対的な同一UIDのcodeを隔離するsandboxではありません。DispatcherのApp認証とJournalをworkspace外の制限されたmodeで保管し、子processにDispatcher認証変数を継承させません。これは偶発的な継承の防止であり、同一OS userからのアクセス禁止ではありません。強制隔離や別sessionの子孫processまで含む確実な停止を保証しません。停止・timeout・不明状態ではOwnerによる照合まで次のタスクを止めます。既存project guard、最小権限、明示的なtask/profile許可、CLI permissionを利用し、本番、merge、破壊的操作、credential/admin、封印評価の承認境界を迂回しません。信頼されない投稿者や任意remote commandを実行しません。

## Read-only Goal pilot

Claude Code 2.1.341でRead限定toolとstream-json出力によるREADMEの非対話実行が2026-12-12に成功しました。新規`goal_readonly.py`は検証済みflag、ローカル指定workspaceとexact Git origin/HEAD、必須のtask単位Owner permitと既存Journal、6 turn/120秒上限、既存Dispatcher Appによるtask取得を利用します。tracked/index差分とuntracked path名を実行前後で比較しますが、ignored file・既存untracked fileの内容までは検証しません。信頼されたworkspaceのhookは動作するため、敵対的codeのsandboxではありません。Journal・制御directoryはworkspace外に置き、機密fileや信頼されないtaskに使用しないでください。限定された最終結果は非公開制御directoryの`result.json`に保存し、CLIはstatusとdigestのみ出力します。`GOAL_CLI_OK`はCLI正常終了の観測であり、独立した受入やevaluatorによる達成の実証ではありません。最終結果の投稿はOwnerが非公開`result.json`を確認し、投稿先への公開許可範囲に収まることを判断した上で、元タスクのlocatorとpublisher引数に加え、`result_publisher.py --control-dir ABS --approved-result-sha256 SHA --approve-publication`でexact SHA-256を承認します。既存Publisherがdigestとtask bindingを照合し、POSTを繰り返さず重複を照合します。モデル出力を自動承認する機能ではありません。旧固定Smokeの結果形式は不変です。停止・drift・不明結果では後続予約を拒否し、照合のためJournalとpermitを保持します。

## Go Dispatcher（新規v2 pilot、未release）

Owner判断により実運用前にGoで再実装し、Python互換維持を目的としない。旧Python testと実v1 recordは証跡であり移行要件ではない。旧Journalのreset・流用は禁止。v2は新しいtask/result markerとOwnerが新規作成するstate directoryを利用し、ローカル指定のcomment IDより後のv2 taskのみ対象とする。

Go executableは標準ライブラリのみを使用する。Linuxの単一process、既存Git/Claude/GitHub App wrapperを再利用し、DB service・SQLite依存なし。非公開のlocal directoryに固定policy、journal、lock、任意のSTOP latchを保持する。flockによる排他、同一directory内write・fsync・rename・directory fsyncで状態遷移を永続化する。起動前reserve、不明実行時は後続停止、POST前intentを記録しexact resultとbot identityをGETで照合、不明POSTは再試行しない。stateはflock/fsyncが機能する信頼済みlocal filesystemのworkspace外に置く。分散Journalではなく、state削除/resetは保護を失わせる。自動復旧やstop resetはない。

初期profileはread-only Claude Goal、6 turn/120秒上限、exact workspace origin/HEAD、tracked/index差分・untracked path確認、Agent環境変数のfilterを適用する。明示的に初期化したlocal policyでrepo/issue、author/publisher ID、期限、新規comment ID下限を許可する。priority 0〜100で降順、同値はFIFO。policyはOwner判断でありGitHub actorのみを承認としない。既定はresult digest・statusのみ投稿し、機密のない信頼済みrepoに対してOwnerが最終文面の投稿を明示有効化できる。secret scannerや敵対的同一UID code/hookの保護ではない。停止・期限・signalはprocess groupに作用し、別sessionの子孫停止を保証しない。自動起動なし。

source directoryでCGO_ENABLED=0にてbuildし、CIでLinux amd64/arm64をbuildする。CLIは agent-dispatcher init --state ABS --policy POLICY.json、agent-dispatcher status --state ABS、agent-github-auth dispatcher -- agent-dispatcher run --state ABS --wait 30m、agent-dispatcher stop --state ABS。waitはpolling windowであり末尾で開始したtaskの強制終了期限ではない。policy期限は別途適用する。waitなしは1 taskまたは保留投稿1件まで。policy JSONのfield: version=2, repo, issue, author_id, publisher_id, after_comment_id, workspace（絶対canonical root）, claude（絶対executable）, expires_at（RFC3339）, publish_text（boolean）。task commentはagent-dispatch/v2に改行し、version=2, task_id（UUID）, repo, profile=goal-readonly, base_sha, prompt, timeout_seconds, priority, expires_atのflat JSONを続ける。本番・破壊的操作は許可しない。

残りはexact-head test/build、Go実機往復、通常開発profileとCodex、startup/idle RSS/CPU実測、Feature binary配布・release。Go executableの検証完了まで旧Python試作を一時保持するが追加機能は実装しない。この実装は実v2 policyやreleaseの承認ではない。

[GitHub App認証](github-agent-identity.ja.md)、[セキュリティ](../SECURITY.ja.md)を参照してください。
