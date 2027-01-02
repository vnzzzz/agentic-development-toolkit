# Claude CLIワーカーの試行

[English](worker.md)

信頼済みホストがGitHub Issueの依頼を取得し、専用Dev ContainerイメージでClaude Codeを起動します。別のコンテナで候補を展開し直して検証します。GitHubへの公開はホストが担当します。取得した依頼を処理したら終了します。常駐サービス、Dispatcherへの登録、旧履歴の移行は不要です。

## 初期設定

mainを既定ブランチとする信頼済み試験リポジトリで、[セキュリティ境界](../SECURITY.ja.md#ホストワーカーの試行)を確認します。PR、独立CI、Ownerの最終承認を必須にします。書き込みを許可する前にpush・PR・コメントで起動する処理を確認してください。同じ依頼を旧新両方で実行しません。

1. macOSまたはLinuxの非rootホストにPython 3.10以上、Git、gh、stdin対応のGitleaks v8、ローカルDockerを用意します。PATHは信頼済みの絶対パスに限定します。Docker設定は専用のものを使うので、必要ならDOCKER_HOSTにローカルのUnixソケットを指定します。
2. Claude Code、依存関係、独立検証コマンドを含み、認証情報を含まない専用Dev Containerイメージを事前にビルドし、ローカルのイメージIDで固定します。ホストの数値UID、読取専用ルート、Git管理情報のない /work で動作する構成にします。検証の入口と合否判定は変更許可範囲の外に置きます。リポジトリのライフサイクルスクリプトやFeatureのマウントはホストで実行しません。
3. 専用の内部DockerネットワークにはClaudeに必要な通信のみ許す信頼済みHTTPSプロキシを接続します。ホスト上のサービス、メタデータ、本番、他案件へのアクセスを遮断します。Dockerのinternal指定だけでは保証できません。プロキシURLに秘密を含めません。
4. 1台・1リポジトリごとにcheckout外に非公開ディレクトリ（0700）を作り、config.jsonを置きます。例のUTC受付開始日時、依頼者の数値ID、イメージIDなどを実際の値に置き換えます。

```json
{
  "repo": "example/project",
  "author": 123,
  "since": "2027-01-02T12:00:00Z",
  "bot": "example-worker[bot]",
  "image": "sha256:<64 lowercase hex characters>",
  "network": "worker-internal",
  "proxy": "http://egress:3128",
  "paths": ["src", "tests"],
  "verify": ["/opt/check"],
  "checks": ["unit"]
}
```

ホストには単一リポジトリ用の短命なインストールトークンをWORKER_GITHUB_TOKENで、公式Claudeのsetup-tokenで取得した値をCLAUDE_CODE_OAUTH_TOKENで渡します。必要に応じて信頼済みの起動処理が新しい値を供給します。設定ファイルやcheckoutに保存しません。ローカル試験はContents・Issues読取、公開時はContents・Pull requests・Issues書込とChecks読取を使います。管理・ワークフロー編集・mainの例外権限は付与しません。

## 依頼方法

Issueに決定と受入条件を記録します。設定したアカウントから新しい独立コメントを1件投稿します。他の議論はプロンプトに含めないため、このコメントに実装に必要な指示をまとめます。

```text
/implement
空入力の処理を修正し、回帰テストを追加してください。
```

ホストのToolkit checkoutから実行します。1行目はClaudeの利用枠を消費して検証済みの作業をローカルに保存します。GitHubへの書き込みは2行目で明示的に有効にします。同じ設定で検証済みの作業も公開対象になります。

```sh
python3 -B scripts/worker.py "$WORKER_DIR"
python3 -B scripts/worker.py "$WORKER_DIR" --publish
```

試験後にOSタイマーで選んだ形式を実行できます。重複起動はロックで防ぎます。1 Issueに依頼は1件です。既存の依頼や設定の変更による作業の差し替えは行いません。Issueを閉じると以後の公開を防げます。非公開ディレクトリにSTOPを置くと全タスクを停止します。送信済みの操作は取り消せません。

## 結果と復旧

- 別のオフライン環境で候補を展開して検証します。失敗の出力は同じClaudeセッションに返します。公開対象は設定した範囲の通常のUTF-8ファイルです。ドットで始まるパスは除外し、変更内容をGitleaksで検査します。公開範囲を事前に確認してください。
- ホストは worker/issue-N に公開します。以降の起動でPRの先端SHAと一致する指定のGitHub Actions検証が失敗していれば、チェック名を渡して修正させます。CIの生ログは渡しません。1 IssueあたりClaude起動は通算3回、各コンテナは30分までです。マージは行いません。
- 進捗の定期報告は不要です。ローカル検証の合格はPRに記録します。公開モードで保留された場合は、他の作業を処理してから通知を1回試みます。ローカルの状態はホストのログで確認できます。終了コードだけでは合否を判断できません。
- Issueごとのwork、session、信頼済みGitデータ、task.jsonは非公開で保持します。push・PR作成・通知の結果が不明な場合は再送せず、次回に照合します。中断時は残存コンテナ、未コミットファイル、リモートの先端とPRを確認して手動で再開します。状態の破棄や無条件の再依頼は避けます。ホスト領域自体の消失には別途バックアップが必要です。
- make worker-check でオフライン試験、make worker-container-check でDockerの分離を確認します。実際のClaudeアカウント、本番アクセス、GitHubへの書き込みは試験しません。運用前に合成データで境界を検証してください。
