# Codex Runner MCP サーバー

`runner-mcp` は、ChatGPT 等から Runner API に作業を委譲する単一利用者向けの Streamable HTTP サーバーです。MCP Go SDK **v1.9.1** と Go **1.27.5** を使用します。

## 操作

- `start_task`: 許可リストのリポジトリ、revision、依頼内容、メッセージごとに一意な `request_id` で作業を開始します。受付後は会話 ID を返し、作業の完了を待ちません。
- `get_task`: 会話、メッセージ、実行中の run、承認待ちを返します。完了や失敗はメッセージの状態と結果から確認します。
- `send_message`: 会話 ID と追加指示、一意な `request_id` を指定します。実行中なら既存の FIFO キューに入ります。
- `list_tasks`: 許可リストに一致するリポジトリを持つ既存会話を列挙します。リポジトリ未設定の会話は公開しません。

作業を自動監視・通知する機能はありません。Runner API の `clientMessageId` に同じ `request_id` を指定して重複を抑えます。`start_task` が会話 ID と warning を返した場合、受付結果は不明です。状態を確認し、必要なら同じ `conversation_id` と `request_id` で再送してください。会話作成自体の応答が失われた場合は会話 ID を取得できません。`list_tasks` で確認してから判断してください。会話作成とメッセージ送信は一つのトランザクションではありません。既に failed になったメッセージは同じ ID で再実行されない場合があります。状況を確認してから新しい ID で指示してください。

承認の応答ツールは提供しません。承認待ちは PWA で人が判断します。新規セッションの既定ポリシーは `on-request` です。すべての操作に必ず確認を求めるものではなく、Codex の判断と実行環境に依存します。既存 `CodexSession` の `spec.execution.approvalPolicy` は自動変更されません。従来の `never` 等のセッションや独自の `CODEX_APPROVAL_POLICY`、`RUNNER_AGENT_URL` の開発構成は、MCP から使う前にポリシーと実際の挙動を確認してください。

## セキュリティ境界

- この MCP サーバーには**利用者認証がありません**。到達できるプロセスは許可リポジトリに紐づく既存会話を含め、閲覧・作業依頼・追加指示ができます。複数利用者の分離には対応しません。
- MCP は `127.0.0.1:8090` に待ち受けます。`MCP_ADDR` はループバック IP のみ受け付け、`0.0.0.0` や Tailnet IP は拒否します。Kubernetes では同じ Pod のネットワーク名前空間を共有する `tunnel-client` などはアクセスできます。Pod 内の他のコンテナ、ノード管理者、`pods/portforward` 権限を持つ主体からも到達できるため、それらを信頼できる主体に制限してください。Service、Ingress、外部プロキシで MCP を公開しないでください。
- OpenAI Secure MCP Tunnel を使用する場合は、OpenAI Platform のトンネルの管理・利用権限と ChatGPT ワークスペースへの関連付けを信頼できる利用者に限定し、トンネルの runtime API key を保護してください。Tunnel にアクセスを許された利用者は MCP の操作を実行できます。利用者ごとの会話分離はありません。
- 既存 Runner API の `/v1/` にも利用者認証はありません。Runner API、PWA、および API への通信経路は、信頼できる単一利用者と必要なワークロードだけが到達できるよう別途保護してください。MCP のループバック制限は Runner API への直接アクセスを制限しません。
- リポジトリ許可リストは MCP から指定できる会話を制限するもので、Codex のコマンドやネットワーク通信のサンドボックスではありません。Runner の権限、Git 認証、承認ポリシー、プロンプトインジェクション対策は別途管理してください。
- MCP はツール名、会話 ID、成功・失敗をログに記録します。利用者の識別はできず、プロンプトと結果は記録しません。

## 配置と ChatGPT 接続

1. Runner API と PWA を配置し、前節のアクセス制御を整えます。
2. 許可するリポジトリの URL を完全一致で設定します。例:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: runner-mcp-config
  namespace: codex-system
data:
  allowed-repositories: |
    https://github.com/example/project.git
```

3. `kubectl apply -k config/mcp` でオプションの MCP Deployment を配置します。通常の `kubectl apply -k config/` には含まれません。初回リリース前は `Dockerfile.runner-mcp` をビルドし、overlay で実在するイメージを指定してください。この Deployment は Service を作成しません。
4. [OpenAI Secure MCP Tunnel の手順](https://developers.openai.com/api/docs/guides/secure-mcp-tunnels)に従い、信頼できる Platform organization と ChatGPT workspace に関連付けたトンネルを作ります。`tunnel-client` を MCP コンテナと同じ Pod のサイドカー等、同じネットワーク名前空間で実行し、上流を `http://127.0.0.1:8090/mcp` に設定します。クライアントのインストール、サイドカー設定、トンネル ID、runtime API key はこのリポジトリでは提供しません。API key は Kubernetes Secret 等で管理し、ログやリポジトリに入れないでください。
5. ChatGPT のカスタム MCP サーバー設定で **Tunnel** と作成したトンネルを選び、認証は **No authentication** を選択します。ツール一覧が見えることを確認し、許可リポジトリへの依頼・進捗・追加指示・承認待ちを実環境で検証してください。利用可否は Platform と ChatGPT の権限設定に依存します。

`tunnel-client` が停止すると ChatGPT は接続できません。Pod の localhost は別 Pod や Tailnet 上の別ホストから直接到達できないため、上記の同一 Pod 構成が必要です。`kubectl port-forward` は一時的なローカルテストに使えますが、それを常設接続として扱わないでください。

設定変更時は Deployment を再起動してください。主要変数は `RUNNER_API_URL`、ループバック IP の `MCP_ADDR`、改行区切りの `MCP_ALLOWED_REPOSITORIES` です。必要な値が欠けた場合は起動しません。
