# Agentic Development Toolkit

[English](README.md)

Owner主体のChatGPT・GitHub・ローカルエージェントによる対話中心の開発を実現する共通基盤です。[最上位の開発目的と設計原則](docs/development-purpose.ja.md)を参照してください。Dev Container Feature `agent-dev`で共通開発環境を提供します。

`agent-dev`は、Claude Code / Codex CLI、GitHub CLI、[vnzzzz/agent-skills](https://github.com/vnzzzz/agent-skills)、GitHub App認証用コマンドなどを共通構成でDev Containerへ導入・設定します。プロジェクト固有のランタイムや依存関係、サービス設定は各プロジェクトで管理します。

## プロジェクトで利用する

`.devcontainer/devcontainer.json`の`features`に`agent-dev`を追加します。

```json
{
  "image": "mcr.microsoft.com/devcontainers/base:bookworm",
  "features": {
    "ghcr.io/vnzzzz/agentic-development-toolkit/agent-dev:2": {}
  },
  "remoteUser": "vscode"
}
```

Featureのバージョンとdigestを固定する場合は`.devcontainer-lock.json`もGitで管理します。導入対象とバージョン方針は[共通Dev Container Feature](docs/dev-container-feature.ja.md)を参照してください。

## GitHub操作をエージェントごとに分ける

Claude CodeやCodexのGitHub書き込みには、個人アカウントとは別のGitHub Appを利用できます。`agent-github-auth`はGitHub上の操作主体とGit commitのAuthor / CommitterをApp botへ揃えます。

設定方法、権限、認証情報、Rulesetは[GitHub Appによるエージェント認証](docs/github-agent-identity.ja.md)を参照してください。

## 任意の開発委譲

[Claude CLIワーカーの試行](docs/worker.ja.md)では、信頼済みホストから専用Dev Containerイメージを起動します。明示的に選択した場合だけ使用し、FeatureやDispatcherには依存しません。

Dispatcherは明示的に許可した範囲のagent taskをlocalで実行する、任意の開発手法です。Feature導入のみで委譲やdaemon起動は有効になりません。通常のmanaged運用は[再利用可能なproject設定と認可](docs/dispatcher-lifecycle.ja.md#再利用可能なproject設定と認可)と任意の自動起動から始めます。[起動と運用ガイド](docs/dispatcher-lifecycle.ja.md)には手動session・復旧手順も、[Dispatcher仕様](docs/dispatcher-pilot.ja.md)にはpolicy・task/result形式を記載しています。

## ドキュメント

- 導入内容、バージョン方針、更新、リリース: [docs/dev-container-feature.ja.md](docs/dev-container-feature.ja.md)
- GitHub Appによるエージェントごとの操作主体の分離: [docs/github-agent-identity.ja.md](docs/github-agent-identity.ja.md)
- 認証情報とセキュリティ境界: [SECURITY.ja.md](SECURITY.ja.md)
- このリポジトリの変更ルール: [AGENTS.md](AGENTS.md)
