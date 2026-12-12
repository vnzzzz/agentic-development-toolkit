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

## Runtime移行（Goを採用候補）

Python試作8492bdfは56 testと実Goal往復検証を通過済み。移行中の参照実装として保持し、Pythonへの製品機能の追加は止める。既存DevContainerでCGO無効のGo単一binaryを目標とし、CIでLinux amd64/arm64向けにbuildし、consumer側にPython/Go toolchainを要求しない。既存GitHub App wrapper、Git、Agent CLIを再利用し、認証基盤・serviceを増やさない。既存Journal schema・lock・重複防止・復旧との互換性を確認してCGO不要SQLite driverを固定選定する。旧状態を勝手に解釈し直さず、代替Journalを自動初期化しない。v1 task/approval/result wire契約と実機証跡を維持する。最初のGo実装はflat canonical digestと実Goalのgolden testのみであり、実行可能なDispatcherではない。Inspector、Journal、bounded process、Publisher、Queueを一貫した単位で移植し、同等のnegative testと最後の実機往復検証を行う。互換性成立後にPythonを配布経路から除外し、2 runtimeを製品に残さない。同一runnerでcold startup・idle RSS/CPU・binary size・build/install影響を実測する。end-to-end時間はnetwork/model実行が支配的。受入前にrelease・自動有効化しない。

## 残るgate

手動Goal往復は成功済みです（[証跡](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7643835406)）。`queue_once.py`は既存Appで単一Issueのローカル承認済みtaskを検知し、最小comment ID（FIFO）を選択・再取得して最大1 Goalを実行します。永続Journalを1つ使用し、workspace外のowner管理0700 state directoryにtask UUID名のpermit directory（`owner_control.py init`で作成）を配置します。state directoryのSTOP latchでpolling・実行を停止します。`--wait-seconds`は任意で最大3600秒、idle時15秒間隔で確認します。CLIにはローカルstate-dir、journal、workspace、Claude executable、repo/queue/issue、author/publisher IDを指定し、permitやJournalを自動作成しません。実行完了はAWAITING_REVIEWを返し、最終文面は従来のレビュー済みPublisherで投稿します。未解決予約やローカル予約なしのremote結果では実行を拒否します。自動起動・未確認文面の自動投稿は行いません。この入口の検証後、再利用可能なOwner policyと自動結果投稿を実装します。自動queue取得には別途Ownerが有効化するpolicy（scope、優先順位、pause/stop、受入）が必要で、既定の自動起動は行いません。Pythonは手動検証の前提（Python 3.11以上の完全な標準ライブラリ）で、Feature組込みとreleaseは別作業です。

[GitHub App認証](github-agent-identity.ja.md)、[セキュリティ](../SECURITY.ja.md)を参照してください。
