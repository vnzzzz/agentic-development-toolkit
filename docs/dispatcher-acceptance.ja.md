# Dispatcherの受入・差し戻し

[English](dispatcher-acceptance.md)

任意のDispatcher workflowを利用するconsumer共通の調整側contract。別queue・remote実行権限・必須review service・自動承認を追加しない。GitHub Issue/PR/CIとimmutable task/result commentを証跡の伝送路とし、実行権限はlocal policyとjournalに置く。ChatGPTはactive turnで検査できる。Feature導入だけでは有効化しない。

## 実行と受入の分離

`PUBLISHED` / `COMPLETED` は実行結果を確認して投稿した意味であり、開発Goalの合格ではない。`COMMAND_EXITED` はnonzero exitを含む。`GOAL_CLI_OK` はCLI完了であり独立したtest成功の証明ではない。stale heartbeatは稼働不明とし、report欠損から成功を推定しない。

委譲前にconsumer Issue/PRへGoal、scope・対象外、exact input commit、profile、必要check、受入条件・承認制約を記録する。raw dataや秘密はlocal保持。[正規Markdown task形式](dispatcher-pilot.ja.md)を使用。固定commandはexact validation見出し・本文のみを受理し、受入条件は周辺Issue/PRに置きremote command argumentにはしない。

## 判定前の確認

1. 設定済みrepository/Issueからexact task/result commentを再取得。未編集・author/publisher ID・UUID・元comment ID・task body SHA-256・repository/profile・input commit・該当branch・存在するpolicy digestを確認。可視Markdownのexact digest `display_sha256` とimmutable全commentを照合する。`result_sha256` は無害化・省略前のraw local reportのdigestであり可視本文とは別。見えていないraw本文の独立検証を主張しない。
2. live statusとjournal由来件数を確認し、既知失敗と不明実行を区別。不明reservation/投稿、identity衝突、証跡欠損・編集、結果不明のstale状態はBLOCKEDとし自動差し戻ししない。journal resetや不明副作用の再試行をしない。権限拒否、残った変更の診断、`recover` による退役は未検証の作業であり、受入証跡ではない。拒否された要求を報告する完了済みの結果は、候補と検証で判断する。agentの報告本文は公開されないため、拒否があってもtaskの目的が達成されたかを確認する。
3. actual exit code、exact commit、該当PR diff、実際のCI run/head、必要check、test scope/data coverageを確認。exit 0だけで全受入条件の合格とはしない。[候補の検証](dispatcher-pilot.ja.md#採用前に候補を検証するopt-in)の `PASSED` も同じで、testなど検証が読むfileの変更を差分で確認する。`DEVELOPMENT_VERIFICATION_FAILED` は既知の失敗であり、通常はREWORKとする。output commitは公開されていない。開発成果は独立してoutput commitを特定する。`base_sha` は受理した入力のみであり、変動branch名は検証commitの証明ではない。
4. 同じIssue/PRへ元task・result・独立証跡のlinkと判定、未確認事項、次のactionを記録。merge、本番、保護data、credential/admin、破壊的操作のOwner承認は維持。

## 判定記録

既存Issue/PRを利用し別管理serviceを追加しない。簡潔な通常comment（dispatcher task envelopeではない）でよい。推奨項目:

| 項目 | 意味 |
| --- | --- |
| Decision | ACCEPT / REWORK / BLOCKED |
| Task | UUID・immutable task comment link |
| Result | immutable result comment link・result SHA-256、または欠損/不明の明示 |
| Input | exact base SHA・該当branch |
| Output | 該当するexact review/test済みoutput SHA |
| Evidence | exact CI/job、PR diff、validation report、actual exit |
| Discrepancy | 未達条件または不明事項 |
| Next action | 後続task、Owner承認、調査 |

- ACCEPT: 記録済み受入条件を証跡が満たす。merge承認ではない。
- REWORK: 既知結果または独立確認済み不一致を修正する。理由と前taskを記録し、再確認したexact commitに新UUIDを付け、既存policy/profile/期限内で新taskを提出。旧task/result編集、UUID再利用、journal reset、rollback代わりのforce pushは禁止。新taskを判定comment threadまたはIssueからlinkする。workerは既存の許可済みtask schemaだけを受理。
- BLOCKED: 証跡欠損/衝突、不明実行/投稿、Owner承認が必要な場合。自動再試行・権限拡張をせず証跡保全・調査。

result完了は後続taskの自動scheduleではない。queue受理は既存の限定local policyに従い、これらの通常commentを権限としない。通常は調整側が受入/差し戻しを判断してから後続taskを投入する。既に許可済みqueueの順序をDispatcherがこの判定で強制するわけではない。新remote markerを権限として解釈しない。

## 統合受入

一般導入前に、同一local許可済みvalidation commandを独立確認した2つのexact input commitで実行し、既知失敗から修正commitへの新UUID・成功を確認。immutable task/result binding、exit/result digest、判定証跡、再起動/replay防止、有限上限、STOPを検証する。

Toolkitの提供側は、runtime非依存の結合fixtureと、公開Feature・実認証App伝送を使った代表的な実Dev Container検証により受入を行う。例外系には再現可能な障害注入を用い、利用projectでの実障害を提供側受入の前提にしない。通常のOwner操作数とresource挙動を測定し、wrapper実行回数と内部HTTP request・token操作数を区別する。未検証条件と測定限界は担当Issueに記録する。

利用側はproject固有の設定・profile・data依存の検証を別途行う。十分検証済みの提供側Issueのcloseを特定consumerの導入に依存させない。汎用的な欠陥はprivate projectの証跡を公開せず提供側へ還元する。

### Dispatcher の負荷を測る

- Toolkit の開発環境で `make test` を実行する。`revoked-grants` 行は、失効済み grant 2 件で導入済み Supervisor を測った結果。起動確認時間には起動と検出（100 ms 間隔の確認と処理時間）を含む。CPU とピーク RSS は終了処理を含む短時間の親プロセスだけが対象で、子プロセスは含まない。定常待機時の負荷はこの値から推定しない。
- 定常待機は有効な grant がない場合と、認可済み 1 件でタスクがない場合を同じ長さで比較する。grant 数、観測時間、アーキテクチャ、版を記録し、前後で同じ Supervisor PID に対して `ps -p PID -o etimes,time,rss` を実行する。CPU 時間は秒単位、RSS は瞬時値。コンテナ統計には無関係の処理も含まれる。通信の累計は独立した検証環境の正常終了後に lifecycle で確認する。単位はラッパーの試行回数で、バイト数や HTTP リクエスト数とは異なる。共有 Supervisor は止めない。
- 認可済みタスクは ID と入力 SHA で結果を照合する。GitHub の両コメントの作成時刻の差と、ローカル記録の `execution.wall_ms`（作業ツリー確認を含むアダプター実行時間）を比較する。差分にはポーリング待ち・準備・公開が含まれ、単一工程には帰属できない。`workspace --json` の論理容量とディスク使用量、CI の工程時間とローカルの実行時間も区別する。
