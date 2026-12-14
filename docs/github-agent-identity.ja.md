# GitHub Appによるエージェント認証

[English](github-agent-identity.md)

`agent-github-auth`は、Claude Code / CodexのGitHub操作を個人アカウントから分離し、エージェント専用のGitHub App botとして実行するためのコマンドです。

GitHub API上の操作主体とGit commitのAuthor / Committerは別ですが、このコマンドは両方を同じApp botへ揃えます。

## 構成

| 操作主体 | GitHub上のアカウント |
|---|---|
| 個人の操作 | GitHubユーザー |
| Claude Code | Claude専用GitHub App |
| Codex | Codex専用GitHub App |

エージェントごとに専用GitHub Appを作成し、リポジトリアクセスと権限をGitHub側で制御します。Appの作成、権限設定、インストール方法はGitHub公式資料を参照してください。[^1][^2][^3]

基本permissionsは次のとおりです。

```text
Metadata       read
Contents       read/write
Issues         read/write
Pull requests  read/write
```

`Actions` / `Checks` / `Commit statuses` は必要な場合のみreadを追加します。`Administration` / `Workflows` / `Secrets` / `Environments` / `Actions write` は既定では付与しません。

リポジトリアクセスは`Only select repositories`を推奨します。認証情報と権限境界の詳細は[SECURITY.ja.md](../SECURITY.ja.md)を参照してください。

## 設定

認証profileにはApp IDだけを保存します。

```bash
agent-github-auth configure claude <APP_ID>
agent-github-auth configure codex <APP_ID>
```

秘密鍵は次へ配置します。

```text
~/.config/agent-dev/github-apps/claude/private-key.pem
~/.config/agent-dev/github-apps/codex/private-key.pem
```

秘密鍵はファイルモード`0600`かつ実行ユーザー所有である必要があります。既定のvolatile modeはrebuildで消失します。trusted containerではconsumerのdevcontainer.jsonで明示的に有効化できます。

```json
{"containerEnv":{"AGENT_GITHUB_APP_STORAGE":"persistent"}}
```

既存containerEnvへ統合してください。Featureは /var/lib/agentic-dev/github-apps にDev Container専用named volumeを提供します。configureを再実行し、表示されたpathへ鍵を配置します。workspaceやbuild contextを経由せず信頼できる外部copyから配置してください。自動移行・fallbackはありません。volatileに戻しても永続volumeは削除されません。削除・失効・trust boundaryはSECURITY.ja.mdを参照してください。

設定確認:

```bash
agent-github-auth status claude
```

`status`はApp、現在のリポジトリへのinstallation、リポジトリ限定Installation Tokenの発行と無効化を確認します。token値は表示しません。GitHub App認証とInstallation Tokenの仕様は公式資料を参照してください。[^4][^5]

## セッション

対話セッション:

```bash
agent-github-auth claude
```

特定のコマンドだけを実行する場合:

```bash
agent-github-auth claude -- claude
agent-github-auth codex -- codex
```

セッション開始時の`origin`を認証対象リポジトリとして固定します。別リポジトリを操作する場合は、そのリポジトリで新しいセッションを開始します。

セッションでは次を強制します。

- `gh` / 認証が必要なGit操作ごとに短命Installation Tokenを発行し、ディスクへ保存しない
- `gh` / Git / commit Author / Committerを同じApp botへ揃える
- 個人の`gh auth`、環境に残ったGitHub token、既存Git credentialを利用しない
- `github.com`以外を対象とする`gh`操作を拒否する
- 別のAuthorization header、credential helper、credential埋め込みURLが有効な場合は操作を拒否する
- GitHub SSHや対話的なcredential入力へ切り替えない

App tokenを利用するGit commandは`fetch` / `pull` / `push` / `ls-remote`に限定します。Git alias経由のネットワーク操作はサポートしません。

秘密鍵が漏えいした場合を含むセキュリティ境界は[SECURITY.ja.md](../SECURITY.ja.md)を参照してください。

## Ruleset

GitHub Appにはdefault branchのbypassを与えません。リポジトリ側では少なくとも次をRulesetで強制します。

- Pull Request必須
- required status checks
- force push禁止
- branch deletion禁止
- GitHub Appによるdefault branch直接更新禁止

Rulesetは`agent-dev`から自動作成しません。設定方法はGitHub公式資料を参照してください。[^6][^7]

## 参考資料

[^1]: [GitHub Docs, Registering a GitHub App](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app)
[^2]: [GitHub Docs, Choosing permissions for a GitHub App](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/choosing-permissions-for-a-github-app)
[^3]: [GitHub Docs, Installing your own GitHub App](https://docs.github.com/en/apps/using-github-apps/installing-your-own-github-app)
[^4]: [GitHub Docs, Authenticating as a GitHub App](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/authenticating-as-a-github-app)
[^5]: [GitHub Docs, Generating an installation access token for a GitHub App](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app)
[^6]: [GitHub Docs, About rulesets](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/about-rulesets)
[^7]: [GitHub Docs, Creating rulesets for a repository](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/creating-rulesets-for-a-repository)

PR公開専用Dispatcher Appの最小権限はContents write、Issues write、Pull requests write、Metadata read。PRコメントPOSTの実機検証でIssues writeのみでは拒否されたため、comment transportは両write権限を要求する。PRはcoordinatorが作成するため、DispatcherにActions writeやWorkflows権限は不要。Actions readはoperatorの明示的な確認用途には有用だが固定Dispatcher transportでは要求しない。用途別token scopeは[Security](../SECURITY.ja.md)参照。`agent-github-auth permissions dispatcher` はrepository限定tokenを発行・失効し、選択した実効権限のみを出力する（空値は権限なし・未対応）。`status` にも同じ情報を表示する。App権限変更後はinstallation側の承認を確認する。公開repositoryの読取成功はwrite権限の証明ではない。
