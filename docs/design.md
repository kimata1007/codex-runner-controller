# Codex Runner Controller 全体設計書

本書は目標アーキテクチャの規範である。図は [diagrams.md](diagrams.md) を参照する。

## 1. 目的と設計原則

**Zero Trust, Maximum Autonomy — AIを信頼せず、既存のChatGPTサブスクリプションとGitHub利用を維持しながら、実行環境を隔離する。**

- Session Pod全体（runner-agent、Codex App Server、Shell、依存パッケージ、PVC、イベント）を非信頼領域とする。
- 管理用固定Token、Refresh Token、暗号化鍵、CA秘密鍵、DB資格情報、Kubernetes API TokenをSession Podへ渡さない。既存ChatGPT認証に必要な短命Access Tokenは明示的な例外とする。完全なSecretless構成とは称さない。
- クラスタ内部はDefault Deny、Fail Closedとし、公開インターネットへの通信は許可する。公開宛先への情報流出やAccess Tokenの窃取・再利用を防ぐ保証はない。
- gVisor、CNI/NetworkPolicy、Workload Identity、mTLS、接続認可を独立した防御層とする。
- Runner APIからSessionへの双方向制御接続を開始する。Sessionから管理サービスへの新規接続は許可しない。
- 既存機能の維持と最小構成を優先する。独立SessionPolicy CRD、GitHub Proxy、Web Proxy、Model Proxyは基本構成に含めない。新しい外部Proxyを必須とせず、APIキー課金へ切り替えない。

信頼境界はKubernetes API、Controller、Runner API、既存Auth Broker、ノードOS、CNI、Node Proxy、Identity Issuerである。ノード・CA・管理主体の侵害は保証範囲外。権限拡張は人間が認可する。外部サービスの認可は当該サービスの実効権限に依存する。

## 2. コンポーネント

| コンポーネント | 責務 |
| --- | --- |
| Mobile/Web Client | 会話、履歴、SSE、承認、権限設定 |
| Runner API | ユーザー認証・会話認可、永続化、FIFO、制御接続、イベント検証 |
| 既存Auth Broker | ChatGPTデバイス認証、Refresh Token保管・更新、Access Token供給 |
| Controller | CodexSession、Pod/PVC/ServiceAccount、認可状態、Idle停止・失効 |
| Session Pod | gVisor上の非信頼runner-agent、Codex App Server、Shell、Git・Webツール |
| Conversation Store | Conversation、Message、Run、Event、Approvalの永続化 |
| Session PVC | 会話固有のCODEX_HOME、履歴、ワークツリー。管理用資格情報を保存しない |
| Identity Issuer | ワークロード検証と短命X.509証明書発行 |
| Node Proxy | DaemonSet、ローカル接続元認証、L4認可、mTLS、監査 |
| CodexSession CRD | 希望状態とController管理の有効な認可状態（Policy Storeの論理機能） |
| CNI / NetworkPolicy | Pod UIDと通信経路の結合、内部通信隔離、公開宛先へのegress制御 |

会話DBはRunner API専用。Sessionから直接アクセスさせない。CRDには会話本文・イベント・資格情報を保存しない。

## 3. Workload Identity

人間の認証とワークロード認証を分ける。SPIFFE URI形式のIdentityを使用する。

- spiffe://codex.local/system/runner-api
- spiffe://codex.local/session/conversation-001/pod/PodUID（正規化UID）

1. Controllerが認可済みCodexSessionからPodと専用ServiceAccountを作る。Pod UID、Node UID、ServiceAccount UID、所有関係はKubernetes APIを正本とする。
2. 信頼されたCNI連携がRunner APIとSession PodのNetwork Namespace、veth、接続世代をそれぞれのPod UIDと結びつける。
3. Node ProxyはAudience限定の投影ServiceAccount TokenでIssuerに接続する。IssuerはTokenReviewとライブなPod/Node/ServiceAccount/DaemonSet・所有関係、対象ワークロードの有効な認可を検証する。
4. Node Proxyはワークロードごとに秘密鍵を生成しCSRを送る。Issuerは自己申告SANを信用せず検証済み情報からIdentityを構成する。
5. Node Proxyが証明書・鍵をPod外に保持する。初期TTLは5分、認可期限を超えず、期限前に更新する。CA鍵はIssuerに隔離する。
6. Pod削除・再作成・移動では旧UIDのルート、発行権限、認可、既存接続を失効させる。IP再利用でIdentityを継承しない。

IP、自己申告ヘッダー、Session IDだけでは認証しない。Runner APIのIdentityも信頼できるローカル接続元とライブなDeployment/Pod/ServiceAccountに結びつける。

## 4. Node Proxyと通信経路

Node Proxyは各対象ノードにDaemonSetとして1つ配置する。Runner APIは対象Session Podの制御用IP・TCPポートに通常のTCP接続を開始する。CNIプラグインが事前に設定したノード側のカーネル通信制御が、この制御接続を透過的に捕捉し、同一ノードの送信側Node Proxyへ転送する。Runner APIはCNIやNode Proxy専用の接続口へ明示的にメッセージを送らない。Runner APIはKubernetes APIから取得した認可済み対象Pod UIDと宛先を対応付け、制御接続を対象UIDに束縛する。

Runner APIのPodネットワーク接続時にもCNI連携を適用する。ノード側の信頼されたNetwork Namespace、vethの接続世代、元の宛先IP・ポートとフローを結びつけ、Node Proxyが実際の送信元Pod UIDをライブなKubernetes APIのPod/Deployment/ServiceAccount/Node情報と照合する。送信元IPのみ、自己申告ヘッダー、単なる同一ノード上のRunner APIの存在を認証根拠としない。複数レプリカも接続元Pod UIDごとに識別する。捕捉用TCP入口への直接接続、送信元偽装、捕捉を経ないSession制御ポートへの到達、宛先のIP再利用による別UIDへの誤接続を拒否する。Node Proxy自身の中継通信は再捕捉しないよう信頼されたノード側で区別する。接続元や対象UIDを検証できなければFail Closedとする。Runner APIとNode Proxy間の専用Unix Domain SocketおよびそのためのhostPath共有は設けない。CNI/Node Proxy自体のノード統合に必要なマウントと権限は別途最小化する。

| 内部機能 | 責務 |
| --- | --- |
| Traffic Interceptor / TCP Listener | CNI/カーネルで捕捉されたTCPフローの送信元Pod UID、元の宛先、対象Pod UIDを検証 |
| Identity Resolver | ライブなPod UID・ノード配置と通信元を照合 |
| Certificate Manager | ワークロード証明書・鍵の取得、更新、破棄 |
| Authorization Engine | 送信元・宛先Identity、ポート、方向、期限の検証 |
| mTLS Transport | TLS 1.3による証明書相互検証と中継 |
| Audit Logger | 許可・拒否・接続ID・Identity・時刻 |

送信側Node ProxyはRunner APIの証明書、受信側Node Proxyは対象Session Podの証明書を使用し、CAチェーン、期限、用途、期待URI SAN、鍵の所有を相互検証する。受信側も独立して認可する。Sessionへの最終区間はCNI/ホスト側で隔離された経路とし、他Podからの直接接続を拒否する。同一ノードでも同じIdentityと送受信認可を適用し、mTLSを維持する（自己ノード内のTLS接続）。証明書はアプリケーションに渡さない。

外向き公開通信はNode Proxy間のmTLS制御経路と区別する。Session Podから既存CNI・ノードのルーティング/NAT等を経由して外部へ接続する。独自Web Proxy等は設けない。CNIプラグインはPod作成・削除時に設定を行い、通信時の強制はカーネル側で行う。既存CNIを置き換えず、必要な追加プラグインを連携させる。実際のCNI/gVisor互換性を必須とする。

## 5. AuthorizationとNetworkPolicy

認可情報の正本はCodexSessionとし、独立したSessionPolicy CRDは設けない。spec.permissionsはユーザー認可済みの希望権限、status.authorizationはControllerのみが更新する実効権限とする。実効権限にはSession UID、Pod UID、Node UID、ServiceAccount UID、observedGeneration、単調増加version、grants、expiresAt、revokedを含める。秘密情報は含めない。

statusサブリソースとRBAC/admissionで更新主体を分離し、UIDの不変性・versionの単調性・同一Pod UIDの失効後再認可禁止を強制する。新Podには新しいUIDと認可を発行する。Node ProxyとIssuerはライブ状態・希望世代との一致を確認する。CRD読取権限が権限変更につながらないことを保証する。権限変更・期限切れ・削除・参照不能時は新規接続を拒否し、既存接続を有限時間内に切断する。

| 通信元 | 宛先 | 許可範囲 |
| --- | --- | --- |
| Runner API | Session Pod | 対象UIDへの認可済み双方向制御接続 |
| Runner API | Conversation Store / Auth Broker | 会話永続化・既存認証 |
| Runner API / Controller | Kubernetes API | 限定RBAC |
| Node Proxy / Issuer | Kubernetes API | 身元・CodexSession認可の限定参照 |
| Node Proxy | Identity Issuer / 対象Node Proxy | 認証済み証明書発行・mTLS |
| Session Pod | 公開インターネット | GitHub、ChatGPT、公開Web、パッケージ等 |
| Session Pod | 指定DNS | 必要な名前解決のみ |
| Session Pod | Runner API / DB / Kubernetes API / 他Session / ノード・内部ネットワーク | 新規接続拒否 |

許可済み接続への応答は別扱いとする。公開egressは実際の宛先IPとルーティングで制御し、DNS再解決・redirect・直接IP・IPv6・同一ノード・Service DNAT・ホスト/メタデータ・クラスタ/組織内部CIDR等の迂回を遮断する。IPv6を安全に制御できない場合は拒否する。公開IPで到達できる管理サービスも除外する。NetworkPolicyのノード通信等の例外はCNI/ホスト側で補う。公開egressを許可する以上、DoHや外部中継を介した公開サービスへの情報送信、L7操作の一律制限は保証しない。

## 6. AI実行環境とライフサイクル

- 1 Conversationにつき最大1アクティブSession、1 Sessionにつき最大1 Pod、同時1 turn。
- 管理・認証・非信頼実行領域をNamespace/RBACで分離。gVisor、Restricted Pod Security、non-root、seccomp、capability drop ALL、no privilege escalation、read-only root filesystem、リソース上限を必須とする。
- hostNetwork/hostPID/hostIPC/hostPath/特権コンテナ/ServiceAccount Token自動マウント/共有書込みを禁止。Session PVCと必要最小限の一時領域のみ書込み可能。
- ControllerはPod起動前から隔離を適用し、Identity・認可・制御経路が整うまでReadyにしない。隔離不能なら実行しない。
- runner-agentはCodex App Serverをstdio JSON-RPCで起動し、initialize、thread/start・resume、turn/start、承認、ストリームを仲介する。
- Runner APIはMessage/Runを保存しFIFOから原子的claim。対象Pod UIDに固定された双方向制御接続で指示、イベント、承認、heartbeat、ChatGPT認証更新を扱う。Sessionから管理APIへの新規接続を禁止。Run/Session所有関係、順序、サイズを検証し、Token更新は対象ユーザー・Sessionに限定しレート制限する。
- Idle時は実行中・承認待ちでないPodを停止。PVCと会話履歴を保持。再開時は新Pod UIDとIdentityを発行。停止・削除前に認可を失効させる。

CodexSessionはconversationId、desiredState、idleTimeoutSeconds、sessionData、execution、repository、permissionsをspecに持つ。statusにはphase、threadId、podName、workspaceClaim、lastActivityAt、observedGeneration、conditions、authorizationを保持する。phaseはSuspended/Starting/Ready/Busy/WaitingForApproval/Failed/Terminating。

## 7. 外部サービスと資格情報

### 7.1 GitHub

既存のChatGPT/Codex連携または既存Git認証経路を維持し、独自GitHub ProxyやGitHub App秘密鍵を追加しない。公開/非公開リポジトリの読み取りと、既存環境で利用可能なpush・PR操作を維持する。非公開リポジトリへのアクセスがChatGPT GitHub App由来か、Gitの資格情報由来かは本書では断定しない。GitHub連携での参照とローカルgit clone/pushを区別して受入試験する。

現行credentialsRef/GIT_AUTH_TOKENは既存Git認証で必要な場合に限る。不要と確認できた環境では設定しない。必要な場合は最小権限・短命化し、管理用資格情報とは区別した明示的な例外として扱う。GitHub側の実効権限・rulesetで保護ブランチ、merge、破壊的操作を制限する。独自Proxyなしでは任意Repositoryや操作をアプリ側で強制制限できるとは主張しない。非信頼PRで特権workflowを実行しない。

### 7.2 Web

専用Web Proxyを設けない。Session Podから公開宛先へのWeb検索、ページ取得、パッケージ取得を許可する。内部宛先へのアクセスは第5節で遮断する。検索APIキーや独自検索サービスは追加しない。外部送信や取得内容の安全性は保証しない。

### 7.3 モデル

既存のChatGPTサブスクリプション認証（デバイス認証、Auth Broker、chatgptAuthTokens）を維持する。Refresh Tokenと暗号化鍵は信頼領域で管理し、必要な短命Access Tokenのみ対象SessionのApp Serverへ渡す。更新要求と応答はRunner APIが開始した双方向制御接続に移す。管理APIへの直接接続を開けない。Access Tokenのログ・永続化を避けるが、非信頼Pod内での窃取・再利用リスクは残る。

初期構成にはModel Proxyを設けず、新規OpenAI APIキー・従量課金への切替を要求しない。将来、既存サブスクリプション・ツール連携と更新処理を実サービスで維持でき、Token隔離の効果を確認できた場合のみ別設計として検討する。独自モデル予算・リクエスト単位認可は基本構成の保証外。

### 7.4 Secretの構成

| Secret / キー | 方針 |
| --- | --- |
| codex-runner-tokens / api-token | Sessionへの注入を廃止。旧内部APIを完全移行後にキーを削除 |
| codex-runner-tokens / agent-token | Sessionへの注入を廃止。既存認証エージェント等の利用が残る間は信頼領域に保持 |
| codex-runner-tokens / runner-auth-encryption-key | 既存Auth Broker用に維持 |
| codex-runner-chatgpt-auth | 暗号化済みChatGPT認証情報を維持 |
| codex-runner-tokens / libsql-auth-token | DB認証を利用する場合は維持 |
| GitHub credentialsRef Secret | 既存Git認証で必要な場合のみ維持 |
| codex-identity-signing-root | 新規：ca.crt、ca.key、bundle.crt。Issuer専用 |
| codex-identity-issuer-tls | 新規：tls.crt、tls.key。Issuer HTTPS用 |
| GitHub App秘密鍵 / Brave Search APIキー / OpenAI APIキー | 基本構成で新規追加しない |

公開信頼バンドルはConfigMap等で配布する。Node ProxyのAudience限定投影ServiceAccount TokenはKubernetesが発行・更新し、手動の固定Secretを追加しない。ワークロード証明書・秘密鍵はNode Proxyが保持し、PodごとのSecretは作らない。SessionのServiceAccount Tokenは自動マウントしない。既存Secretのオブジェクトごとの削除は残存利用者を確認してから行う。

## 8. APIとデータ

公開APIはRunner APIに限定する。Tailnet等は到達範囲を制限するが、ユーザー認証・会話所有権の検証を省略しない。

- POST /v1/conversations
- GET /v1/conversations/{id}
- GET /v1/conversations/{id}/messages
- POST /v1/conversations/{id}/messages
- GET /v1/runs/{runID}/events
- POST /v1/approvals/{runID}/{requestID}

データモデル:

| Entity | 主な属性 |
| --- | --- |
| Conversation | id, user_id, title, status, codex_session_name, created_at, updated_at |
| Message | id, conversation_id, role, content, sequence, status, client_message_id, created_at |
| Run | id, conversation_id, message_id, thread_id, status, started_at, completed_at, error_code, error_message |
| Event | id, run_id, sequence, event_type, payload, created_at |
| Approval | id, run_id, request_id, action_type, summary, status, response, created_at, resolved_at |
| CodexSession.status.authorization | session_uid, pod_uid, node_uid, service_account_uid, grants, observed_generation, version, expires_at, revoked |
| SecurityAudit | timestamp, source_identity, destination_identity, operation, decision, reason, request_id |

Messageはconversation_idとsequenceを一意とし、client_message_idで冪等に処理する。Runの状態はqueued/running/waiting_approval/completed/failed/interruptedとする。永続化を先に行い、SSE再接続で必要な履歴を復元する。SecurityAuditには秘密、検索語や本文等の機密データを無条件に保存しない。保管期間・アクセス権を設定する。

## 9. 障害と運用

| 障害 | 挙動 |
| --- | --- |
| Node Proxy / CNI | 管理経路の直接通信へフォールバックしない。隔離が不成立ならSessionを停止 |
| Identity Issuer / 認可参照 | 新規認証・認可を拒否。既存接続も期限・失効に従い切断 |
| Runner API / DB | 永続化できない実行を開始せず、再接続・冪等処理で復旧 |
| Controller | 再起動後reconcile。多重Podを作らない |
| Session Pod | 新Identityで再作成しPVCからresume |
| Auth Broker / 外部サービス | 認証更新失敗時は操作失敗。管理TokenやAPIキーの追加注入へフォールバックしない |

外部書込み結果不明時は無条件再試行しない。DB/PVCバックアップ、CA鍵保護・ローテーション、監査ログ、リソース上限を運用要件とする。

## 10. 実装・受入条件

以下は設計の採用方針ではなく、本番有効化の必須合格条件。単一ノードと複数ノードの実クラスタ相当環境で検証する。

| 検証 | 合格条件 |
| --- | --- |
| TCP制御経路 | 透過捕捉、実送信元Pod UIDと元の宛先の結合、別Pod偽装・捕捉入口への直接接続・迂回・IP再利用の拒否。複数レプリカ、再配置、再起動、捕捉不能時のFail Closedを確認 |
| Workload Identity / mTLS | 他Pod・他Node・旧UIDの偽装、不正CA、期限切れ、別Identity、平文を拒否。同一ノードも認可 |
| CodexSession認可 | status更新権限、単調version、UID束縛、失効後再認可禁止、旧世代拒否、既存接続切断 |
| CNI / NetworkPolicy | 同一・異なるノード、直接IP、IPv6、DNS、DNAT、ホスト・メタデータ経由の内部アクセスを拒否し公開egressは動作 |
| 資格情報 | Sessionに管理用固定Token、Refresh Token、CA鍵、DB資格情報、Kubernetes API Tokenがない。Access Token例外と任意Git認証を明示 |
| Sandbox | ホスト・他Session・共有データへのアクセス拒否、リソース上限 |
| ChatGPT | 現行サブスクリプションで実推論、更新、再開、既存ツール連携が動作。APIキー課金を要求しない |
| GitHub | 実際の認証経路を秘密値を出さず特定し、既存の非公開repo参照・clone/fetch・push/PR操作の利用範囲を維持。保護ブランチ等の実効制限を確認 |
| 正常系 | 会話、承認、イベント、heartbeat、検索、取得、編集、ビルド、テスト |
| 障害系 | Proxy/CNI/Issuer/認可/認証更新障害時にFail Closed。復旧時も権限逸脱なし |

独自外部Proxyの削除や認可統合は設計上の決定であり、実サービスでの検証済みという意味ではない。既存のGitHub認証経路は実機で確認する。完全Secretless、公開宛先へのデータ流出防止、外部L7操作の全面的な強制制限は本構成の保証外とする。

## 11. 参考資料

- [既存のCodex認証](codex-authentication.md)
- [既存のリポジトリ初期化](repository-workspace-bootstrap.md)
- [Kubernetes ServiceAccount](https://kubernetes.io/docs/concepts/security/service-accounts/)
- [Kubernetes NetworkPolicy](https://kubernetes.io/docs/concepts/services-networking/network-policies/)
- [Kubernetes Pod Security Standards](https://kubernetes.io/docs/concepts/security/pod-security-standards/)
- [SPIFFE](https://spiffe.io/)
- [TLS 1.3 (RFC 8446)](https://www.rfc-editor.org/rfc/rfc8446)
- [gVisor](https://gvisor.dev/)
