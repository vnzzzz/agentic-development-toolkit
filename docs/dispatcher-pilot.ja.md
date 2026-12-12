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

## 残るgate

導入済みCLIの非対話Goalの契約を検証し、Ownerによる明示許可、限定的な結果報告、停止・異常処理を持つ最小の単一タスク実行cycleを検証します。自動queue取得には別途Ownerが有効化するpolicy（scope、優先順位、pause/stop、受入）が必要で、既定の自動起動は行いません。Pythonは手動検証の前提（Python 3.11以上の完全な標準ライブラリ）で、Feature組込みとreleaseは別作業です。

[GitHub App認証](github-agent-identity.ja.md)、[セキュリティ](../SECURITY.ja.md)を参照してください。
