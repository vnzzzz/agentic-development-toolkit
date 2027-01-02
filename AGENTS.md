# Repository作業ルール

**すべての設計・実装・レビューは[開発の最上位目的と設計原則](docs/development-purpose.md)に従います。** 機能の成立だけでなく開発体験全体の改善を判断基準とします。

このrepositoryは共通開発基盤のsource、test、CI、release、設計文書を管理します。consumer projectのsourceやSkill collectionを管理しません。

## Security constraints

- credential、token、認証済みconfigをFeature source、test fixture、artifactへ含めない。
- hostのcredential directory、SSH directory、Docker socketをFeatureからmountしない。
- 外部GitHub Actionsはfull commit SHAで固定し、workflow permissionは必要最小限にする。
- release workflowでは個人PATを使わず、workflow固有の`GITHUB_TOKEN`を使う。
- 既にpublish済みのexact Feature versionを上書きしない。GHCRのversion照会を判定できない場合もreleaseを止める。
- testを通すためにsecurity boundaryやvalidationを弱めない。

## Scope

- Featureの配布境界は`src/<feature-id>/`とする。配布後にrepository外のfileへ依存させない。
- `test/<feature-id>/`は対応するFeatureを実containerで検証する。
- project固有runtime、service、port、dependency、task profile、検証条件、data権限はconsumer repositoryまたはprivate local policyへ置く。
- Toolkitは個人開発の共通基盤とし、特定consumerへのhardcode・必須依存を追加しない。Dispatcherは任意の開発手法であり、Feature導入のみでは有効化しない。既存の手動/CLI/CI開発を維持する。
- consumer repositoryをこのrepository配下へcloneするworkspace機構、Skill探索link、submodule管理を追加しない。
- Claude Code / Codexの既定versionはFeature metadataだけで管理し、別のdependency manifestへ複製しない。
- repository自身の`.devcontainer`は公開済み`agent-dev`だけを参照し、編集中の`src/agent-dev`をlocal Featureとして参照しない。

## Workflow

1. Featureの挙動を変更する場合は`src/agent-dev/`と対応するtestを更新する。
2. `src/agent-dev/devcontainer-feature.json`のSemVerはPRごとではなく、前回公開版から次の統合リリース全体の互換性を評価して更新する。開発中のexact identityはcommit SHAとCI証跡で管理し、公開前に次のversionを確定する。詳細は[Featureのversion/release方針](docs/dev-container-feature.md)に従う。
3. Claude Code / Codexの既定versionを変える場合はFeature metadataを更新し、実container testで導入結果を確認する。
4. `make validate`を実行する。
5. Dockerが利用できる場合は`make test`も実行する。
6. PRでは`feature-ci`と`security`が成功していることを確認する。
7. self-hosting用`.devcontainer-lock.json`は未公開versionへ先行更新しない。新versionのrelease後、必要に応じて別changeで`devcontainer upgrade`する。

## Delegation and Owner control

- Ownerの直接参加・pause/cancel・最終受入を尊重し、通常タスクの委譲範囲はOwnerが明示的に許可する。役割と協働原則は上記の開発目的を正本とする。
- merge、破壊的操作、本番操作、credential/admin、保護された評価資産のgateは明示的なOwner承認を維持する。GitHub actorだけを承認の証拠にしない。Ownerが明示したpolicyと実タスク検証なしに自動実行を有効化しない。
- 通常開発は[専用Dev ContainerのCLIワーカー](docs/worker.md)を検証して移行する。ホストで受付・公開し、実装と独立検証には別々のcontainerを使う。実装用にGitHub書込・本番・配信・DB権限を渡さない。DinD・Docker socketのmountは禁止。旧Dispatcherのgrant・journal互換を新経路に持ち込まない。既存の未公開成果は保全する。

## Documentation

- 開発目的と設計原則は`docs/development-purpose.md`を正本とする。READMEは目的への入口と基本workflowだけを記載する。
- Featureのconsumer contract、version、releaseは`docs/dev-container-feature.md`を正本とする。
- trust boundaryとcredentialの扱いは`SECURITY.md`を正本とし、GitHub Appの設定手順は`docs/github-agent-identity.md`に置く。
- Dispatcherのpolicy・task/result・profile・実行契約は`docs/dispatcher-pilot.md`、起動・停止・storage・再開・稼働確認は`docs/dispatcher-lifecycle.md`、結果検証と受入判断は`docs/dispatcher-acceptance.md`を正本とする。
- 実装時点の検証結果はIssue/PRに残し、利用者向け文書には現行契約・検証限界・必要な再検証条件を記載する。sourceのversionと公開済みFeatureのversionを混同しない。
- repository利用者向けdocumentationは英語をcanonicalとし、対応する`*.ja.md`を日本語translation mirrorとする。
- canonical文書を変更するPRでは、対応する日本語mirrorも同じPRで更新する。日本語側だけの表現修正はcanonical変更を要求しない。
- 同じ仕様を複数documentへ複製しない。文書には目的・設計判断・公開契約・利用手順・制約を残す。private実装の処理順、内部定数やCLI組立てなどは読みやすいcodeを正本とし、codeだけでは失われる理由・不変条件・資源の寿命だけを実装近傍のcommentで補う。文書数・文字数・comment率を目標にしない。

## Supporting documents

- [README.md](README.md)
- [docs/dev-container-feature.md](docs/dev-container-feature.md)
- [SECURITY.md](SECURITY.md)
