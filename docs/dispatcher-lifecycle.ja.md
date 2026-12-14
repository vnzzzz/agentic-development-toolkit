# 任意のdetached Dispatcher lifecycle

[English](dispatcher-lifecycle.md)

Dispatcherは選択可能な開発手法であり、必須開発環境やhost管理serviceではない。Feature導入だけでは起動しない。foreground、手動CLI、CIは従来通り。consumerはprivate policy・project固有commandを管理する。承認・task/result・stateの仕様は[Dispatcher contract](dispatcher-pilot.ja.md)を参照。

明示承認した有限task数と期限の限定worktree sessionを初期化後、foregroundまたはdetached起動を選択する。

```sh
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/private/session --wait 8h --detach
agent-dispatcher inspect --state /absolute/private/session
agent-dispatcher stop --state /absolute/private/session
```

Appの実設定に合うstorage modeを使用（例はpersistent）。stateはworkspace外の信頼済みprivate filesystemに置き、rebuildをまたぐ永続化は明示選択したstorageで行う。local policyの `state_storage` は `volatile`（container-local、rebuild前に保全）または `persistent`（operatorが別途用意した専用mount）を選ぶ。省略はlegacy/unknown。宣言自体はmountやrebuild後の残存証明ではない。agent credential volumeにstateを置かない。永続化する場合はconsumer所有の専用volumeをprivate state親directoryに明示mountし、remote UID・0700で準備してその配下の新規state pathを使用する。volume追加・移行・削除・restartの自動化は行わない。実mountとrebuild後journalの残存を確認する。detached起動は正のpolling window（最大24h）を必須とし、期限・task上限も適用する。STOP済み、期限切れ、上限到達、不明workありのsessionはdetached起動不可。保留・不明workの照合はforegroundのOwner確認とし、journalをresetしない。clean idle sessionは固定policyが有効な間のみ明示再起動できる。

例えばconsumerの既存 `mounts` 配列に次のentryを明示追加できる（Toolkit Featureの既定値には追加しない）。

```json
{"source":"agentic-dev-dispatcher-state-${devcontainerId}","target":"/var/lib/agentic-dev/dispatcher-state","type":"volume"}
```

mount準備後にoperatorが所有者・mode（remote UID・0700）を確認し、その配下の新規pathを `--state` に、private policyの `state_storage` を `"persistent"` に設定する。App storageとは独立した選択である。hostから実mountを確認すること。`/var/lib/agentic-dev` 配下というだけでは永続性の証拠にならない。既存journalへの上書きmountや暗黙移行は禁止。

launcherは既存App wrapperをterminal handleなしの独立Linux sessionで起動。childは既存journal排他lock取得・policy読込・不明work確認・App repository scope検証・任意live status初期化の後、継承pipeでreadinessを通知する。起動元からのack前にtaskを開始せず、EOF・timeout・認証失敗はtaskを許可しない。preflight中からack pipeを監視し、起動失敗時はowned subprocessをcancel、起動group強制終了前に制限付きgraceful cleanupを行う。強制終了時はcleanup不明であり、全子孫終了の証明ではない。launcherは常駐supervisorではない。systemd、cron、PID file、Docker socket、新service、自動restartなし。state lockに加え同一UID・container filesystemのsession間排他を行う（下記参照）。孤児processを回収するcontainer initを利用する。

`inspect` は最終detached lifecycle metadata（STARTING/ACTIVE/EXITED/HALTED）、state/container lockのprobe、policy/journal件数、宣言storage（永続性未検証）、累積launch intent、観測済みadapter return、command exit件数、実行deadline失敗、観測済みadapter wall timeを表示する。不明launch/exitは別集計し、legacy recordは不明のまま。detached終了metadataは取得可能なLinux Dispatcher自身のCPU時間・peak RSSを含むがworker tree全体ではない。`remaining_worker_processes` はnull（未検証）で、idle lock・終了snapshotは逸脱した子孫process不在の証明ではない。特にcontainer異常終了後のmetadataは現時点の稼働証明ではない。raw stdout/stderr logは保持せず、detached時のwrapper出力は破棄する。journalは永続実行証跡。preflight失敗時は一般化した起動errorとし、診断はforeground起動を利用する。handshakeはpreflight/ackを確認するもので無期限の稼働保証ではない。不明ackは盲目的再試行せずinspectする。STOPはsessionの永続latchで実行中も検査する。PID指定signal commandは公開しない。

Dev Container lifecycle hookは未有効化。自動起動・再開、実認証consumer検証、worker tree全体のresource実測、remote cancelは別残作業。同一UID実行はOS sandboxではなく、別sessionのworker子孫停止は保証しない。

### 追加の起動・再開安全条件

state lockに加え、同一container filesystem・実効UIDの固定private `/tmp/agent-dispatcher-<effective-uid>/lock` を使用し、異なるstate directoryからのDispatcher同時実行も拒否する。実行中にlockを削除しない。異なるUID・別 `/tmp` mountは対象外のため、consumerは単一の非特権dispatcher identityを使用する。既存STARTING/ACTIVE/HALTED snapshotはclean shutdownの証明ではなく、detached再開を拒否する。必要に応じforegroundで確認・reconcileし、新たなdetached sessionは新規限定policyで開始する。lifecycle証跡を編集/resetしない。
