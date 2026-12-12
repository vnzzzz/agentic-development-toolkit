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

元のtask ID、queue locator、固定base SHA、Journalパス、独立確認済みのpublisher bot user ID（数値）を指定します。`--approve-publication` は明示的な手動操作です。Publisherはinstallation scopeと元タスクとの紐付け、投稿されたコメントのactorを照合し、モデルの生出力を含まない限定的な結果を投稿します。実GitHub App検証は未実施です。

Journalの隣に作成する排他的な投稿intentファイルは保持します。投稿成否が不明な場合はリモートを照合し、intentの削除やPOSTの自動再試行は行いません。既存の完全一致する結果との照合は可能ですが、不明状態での再投稿はしません。単一の信頼されたJournalパスの保護であり、分散workerやJournalの複製には対応しません。

## 残るgate

既存App sessionの環境変数やファイル権限は、同一UIDのworkerに対する隔離境界ではありません。AgentがPublisherの鍵、Journal、制御コードの変更権限を共有しないことが必要です。任意タスクや無人実行の前に、workerと制御側のidentity分離、実効的なアクセス制限、停止・承認policyを実証します。Pythonは現時点で手動の検証前提（Python 3.11以上の完全な標準ライブラリ）であり、Featureへの組込み・releaseは別作業です。

[GitHub App認証](github-agent-identity.ja.md)、[セキュリティ](../SECURITY.ja.md)を参照してください。この試作は自動起動やreleaseを承認するものではありません。
