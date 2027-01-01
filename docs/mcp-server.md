# Codex Runner MCP サーバー

`runner-mcp` は ChatGPT 等の MCP クライアントから Runner API に作業を委譲する、単一利用者向けの Streamable HTTP サーバーです。MCP Go SDK は **v1.9.1**、Go は **1.27.5** に固定しています。接続には別途 OAuth 2.1 対応の認可サーバーが必要です。

## 操作

- `start_task`: 許可リストのリポジトリ、revision、依頼内容、各メッセージで一意な `request_id` を指定します。Runner がメッセージを受け付けると会話 ID と受付結果を返し、作業完了は待ちません。Pod の起動には時間がかかる場合があります。
- `get_task`: 会話、メッセージ、実行中の run、承認待ちを返します。完了や失敗はメッセージの状態と結果から確認します。後から自動通知する機能はありません。
- `send_message`: 会話 ID、追加指示、一意な `request_id` を指定します。実行中なら既存の FIFO キューに入ります。
- `list_tasks`: 許可リストに一致するリポジトリを持つ既存会話を列挙します。リポジトリ未設定の会話は公開しません。

Runner API の `clientMessageId` に同じ `request_id` を指定して重複を抑えます。`start_task` が会話 ID と warning を返した場合、受付結果は不明です。状態を確認し、必要なら同じ `conversation_id` と `request_id` で再送してください。会話作成自体の応答が失われた場合、会話 ID は取得できません。`list_tasks` で確認してから判断してください。会話の作成とメッセージ送信は一つのトランザクションではありません。既に failed になったメッセージは同じ ID で再送しても再実行されない場合があります。状況を確認してから新しい ID で指示してください。

承認の応答ツールは提供しません。承認待ちは PWA で人が判断します。新規セッションの既定ポリシーは `on-request` です。この設定はすべての操作に必ず確認を求めるものではなく、Codex の承認判断と実行環境に依存します。既存 `CodexSession` の `spec.execution.approvalPolicy` は自動変更されません。従来の `never` 等のセッションや独自の `CODEX_APPROVAL_POLICY` がある場合は、MCP から使う前に管理者がポリシーと実際の挙動を確認してください。`RUNNER_AGENT_URL` を使う開発構成も同様です。

## セキュリティ境界

- OAuth 認可サーバーは HTTPS で、MCP の OAuth discovery、Authorization Code + PKCE、および RFC 7662 トークン introspection をサポートするものを用意します。ChatGPT 側のクライアント登録方式（静的クライアントまたは CIMD 等）も認可サーバーと互換である必要があります。このサーバー自身は認可サーバーを提供しません。
- 各トークンについて introspection の `active`、厳密に一致する `sub` と `aud`、未来の `exp`、`runner:use` scope を検証します。introspection 不可・不正な応答は拒否します。未認証でもツールの定義は取得できますが、ツール実行はできません。全ツールに OAuth のメタデータを付け、未認証の呼び出しは ChatGPT の認証チャレンジを返します。
- `MCP_ALLOWED_SUBJECT` は一人の安定した subject に限定します。この利用者は許可リポジトリに紐づく**既存会話も含めすべて**閲覧・操作できます。会話ごとの所有者分離はありません。共有・マルチテナント環境で使わないでください。
- 既存の Runner API `/v1/` は利用者認証がありません。**Runner API、PWA、MCP と Runner API の通信経路は、信頼できる単一利用者と必要なワークロードだけが到達できるよう別途保護**してください。MCP の認証や許可リストは API への直接アクセスを制限しません。公開 HTTPS プロキシは MCP の `/mcp` と `/.well-known/oauth-protected-resource/mcp` のみに接続し、Runner API を公開しないでください。TLS 終端から MCP までの通信も信頼できるネットワークで保護してください。
- リポジトリ許可リストは MCP から指定できる会話を制限するもので、Codex のコマンドやネットワーク通信のサンドボックスではありません。Runner の権限、Git 認証、承認ポリシー、プロンプトインジェクション対策は別途管理してください。MCP の出力はリポジトリやコマンドからの信頼できない内容を含み得ます。
- MCP の操作ログは OAuth subject、ツール名、会話 ID、成功・失敗を記録します。プロンプト、結果、トークンは記録しません。API/PWA 経由の操作を含む完全な利用者監査ではありません。

## 配置

1. 先に Runner API と PWA を配置し、前節のアクセス制御を整えます。安全な HTTPS の MCP エンドポイント（例 `https://mcp.example.com/mcp`）と認可サーバーを用意します。Secure MCP Tunnel の場合も OAuth 認可サーバー自体はブラウザーおよび MCP サーバーから到達可能にする必要があります。
2. 認可サーバーで、上記 MCP URL を audience/resource、`runner:use` を scope とするトークンを発行できるようにし、introspection 用の HTTP Basic 認証を使う confidential client を作ります。`sub` が許可利用者を一意かつ安定して表すこと、introspection が `aud`、`exp`、`scope` を返すことを確認してください。
3. `codex-system` namespace に次の ConfigMap と Secret を、実際の値で作成します。Secret は Git にコミットしないでください。repository は完全一致で比較します。

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: runner-mcp-config
  namespace: codex-system
data:
  resource-url: https://mcp.example.com/mcp
  oauth-issuer: https://id.example.com
  introspection-url: https://id.example.com/oauth/introspect
  allowed-subject: replace-with-stable-oauth-subject
  allowed-repositories: |
    https://github.com/example/project.git
---
apiVersion: v1
kind: Secret
metadata:
  name: runner-mcp-oauth
  namespace: codex-system
stringData:
  client-id: replace-with-introspection-client-id
  client-secret: replace-with-introspection-client-secret
```

4. `kubectl apply -k config/mcp` で任意の MCP コンポーネントを配置します。初回リリース前は `Dockerfile.runner-mcp` をビルドして自身のレジストリへ配置し、overlay でイメージを指定してください。通常の `kubectl apply -k config/` には含まれません。外部公開する場合は TLS を終端するプロキシを追加し、上記 2 パスだけをこの Service へ転送します。
5. ChatGPT のカスタム MCP サーバー設定で HTTPS URL または利用可能な Secure MCP Tunnel を選び、OAuth で接続します。ワークスペースやプランの制約が適用されます。MCP サーバーへ到達できても IdP の設定が合っていなければ OAuth は完了しません。接続後、ツール一覧、許可リポジトリでの依頼、進捗、追加指示、承認待ちを実環境で確認してください。

設定変更時は Deployment を再起動してください。デフォルト待受は `127.0.0.1:8090`、Kubernetes マニフェストでは `:8090` です。主要変数は `RUNNER_API_URL`、`MCP_RESOURCE_URL`、`MCP_OAUTH_ISSUER`、`MCP_OAUTH_INTROSPECTION_URL`、`MCP_OAUTH_CLIENT_ID`、`MCP_OAUTH_CLIENT_SECRET`、`MCP_ALLOWED_SUBJECT`、改行区切りの `MCP_ALLOWED_REPOSITORIES` です。必須項目が欠けた場合は起動しません。
