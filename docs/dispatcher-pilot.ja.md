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

## 隔離設計のgate

新たなcredential基盤を作るのではなく、最小限で実効性のある実行境界を優先します。既存DevContainerのremote userがsudoやworkspaceの変更権限を持つ場合、同一containerでUIDを分けるだけでは不十分です。制御側のコードは改変不能とし、鍵・Journal・permitの非公開保管場所と、workerから制御不能な実行supervisorを必要とします。workerからこれらのpath、制御processのmemory、特権host mount、Docker socket、sudo/root escape、人間用credentialへのアクセスを禁止します。worker独自のCLI/model認証・repository権限は明示的にscopeを限定します。別containerまたは制限された同一container UIDを候補とし、実consumer環境でこれらの条件を検証して構成を選択します。実credential・タスク投入前にダミー資産で拒否を検証します。停止は切り離された子孫processも含む実行境界全体を対象とし、現状のprocess group停止のみでは不十分です。停止のためにworkerへDocker socketや特権を与えてはいけません。

## 合成隔離probe

最初の隔離実験は制御側のDockerテストであり、Agent launcherではありません。ローカルにある信頼済みDebian系imageをexact image IDに解決し、固定の合成commandのみ実行します。bind mountなし、networkなし、root filesystem read-only、非root UID、capabilityなし、no-new-privileges、既定seccomp、resource制限を適用します。実効設定と別sessionに分離したprocessのcontainer単位の停止を検証します。projectのmount、モデル起動、実credentialの読み取りは行いません。既存feature-ciのDocker runnerで実行し、新規workflowは追加しません。

手動再現する場合は、imageが既に存在する承認済みDocker制御環境から実行します（Researchi workerでは実行しません）。

```bash
bash test/agent-dev/dispatcher/containment_probe.sh mcr.microsoft.com/devcontainers/base:bookworm
```

削除するのはテストが作成した2個の使い捨てcontainerのみです。作成成否が不明な場合は固有名を報告し、operatorが確認します。合成テストの成功はconsumerの実container runtime、network有効worker、credential注入、project workspace、本番supervisorの検証を意味しません。

## 残るgate

既存App sessionの環境変数やファイル権限は、同一UIDのworkerに対する隔離境界ではありません。AgentがPublisherの鍵、Journal、制御コードの変更権限を共有しないことが必要です。任意タスクや無人実行の前に、workerと制御側のidentity分離、実効的なアクセス制限、停止・承認policyを実証します。Pythonは現時点で手動の検証前提（Python 3.11以上の完全な標準ライブラリ）であり、Featureへの組込み・releaseは別作業です。

[GitHub App認証](github-agent-identity.ja.md)、[セキュリティ](../SECURITY.ja.md)を参照してください。この試作は自動起動やreleaseを承認するものではありません。
