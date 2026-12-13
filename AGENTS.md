# Repository作業ルール

このrepositoryはDev Container Featureのsource、test、CI、release設定だけを管理します。consumer projectのsourceやSkill collectionを管理しません。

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
2. release対象の変更では`src/agent-dev/devcontainer-feature.json`のSemVerを更新する。
3. Claude Code / Codexの既定versionを変える場合はFeature metadataを更新し、実container testで導入結果を確認する。
4. `make validate`を実行する。
5. Dockerが利用できる場合は`make test`も実行する。
6. PRでは`feature-ci`と`security`が成功していることを確認する。
7. self-hosting用`.devcontainer-lock.json`は未公開versionへ先行更新しない。新versionのrelease後、必要に応じて別changeで`devcontainer upgrade`する。

## Delegation and Owner control

- Ownerが開発全体を統括し、Goal、優先順位、scope、レビュー時点、方針変更、pause/cancel、最終受入を決定する。ChatGPTはOwnerの方針に基づく委譲先であり、Claude/Codexは実行を委譲されるworkerとする。
- Dispatcherは指示と結果の伝送を自動化する。Ownerのレビュー・優先順位決定・介入を置換しない。通常タスクの委譲範囲はOwnerが明示的に許可する。
- merge、破壊的操作、本番操作、credential/admin、保護された評価資産のgateは明示的なOwner承認を維持する。GitHub actorだけを承認の証拠にしない。既存DevContainer内の信頼されたAgentをMVPの前提とし、同一UIDの強制隔離は保証しない。追加container・DinD・Docker socketを導入しない。Ownerが明示したpolicyと実タスク検証なしに自動実行を有効化しない。

## Documentation

- READMEはrepositoryの目的、基本workflow、入口だけを記載する。
- Featureのconsumer contract、version、releaseは`docs/dev-container-feature.md`を正本とする。
- trust boundaryとcredentialの扱いは`SECURITY.md`を正本とする。
- repository利用者向けdocumentationは英語をcanonicalとし、対応する`*.ja.md`を日本語translation mirrorとする。
- canonical文書を変更するPRでは、対応する日本語mirrorも同じPRで更新する。日本語側だけの表現修正はcanonical変更を要求しない。
- 同じ仕様を複数documentへ複製しない。

## Supporting documents

- [README.md](README.md)
- [docs/dev-container-feature.md](docs/dev-container-feature.md)
- [SECURITY.md](SECURITY.md)
