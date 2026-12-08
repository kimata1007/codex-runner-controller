# Codex Runner Controller アーキテクチャ図

[design.md](design.md) の目標設計を示す。矢印は原則として新規接続を開始する方向であり、制御接続の応答は同一接続を使用する。公開egressと管理用mTLS経路を区別する。

## C4 Level 1: System Context

```mermaid
C4Context
title Level 1: Codex Runner Platform
Person(user, "User", "会話と権限設定")
System(platform, "Codex Runner Platform", "隔離されたAI実行環境")
System_Ext(tailscale, "Tailnet", "到達範囲を制限")
System_Ext(chatgpt, "ChatGPT / Codex", "既存サブスクリプション認証・推論・利用可能なツール")
System_Ext(github, "GitHub", "既存認証経路によるGit・PR")
System_Ext(web, "Public Internet", "公開Web・パッケージ")
Rel(user, platform, "ユーザー認証済み会話")
Rel(user, tailscale, "接続")
Rel(tailscale, platform, "到達範囲を制限")
Rel(platform, chatgpt, "既存の認証・推論")
Rel(platform, github, "既存のGitHubアクセス")
Rel(platform, web, "公開egress")
```

## C4 Level 2: Container View

```mermaid
C4Container
title Level 2: Codex Runner Platform
Person(user, "User", "会話・権限設定")
System_Ext(chatgpt, "ChatGPT / Codex", "サブスクリプション")
System_Ext(github, "GitHub", "Git・PR")
System_Ext(web, "Public Internet", "公開Web・パッケージ")
Container_Boundary(platform, "Kubernetes Cluster") {
    Container(api, "Runner API", "Go", "ユーザー認証、FIFO、実行制御、SSE")
    Container(broker, "Existing Auth Broker", "Go / auth agent", "ChatGPT認証・更新")
    ContainerDb(db, "Conversation Store", "libSQL", "会話・Run・Event")
    Container(controller, "Controller", "Go", "ライフサイクル・実効認可")
    Container(kube, "Kubernetes API", "Kubernetes", "Pod UID・Node・ServiceAccount")
    ContainerDb(session, "CodexSession CRD", "Kubernetes", "spec.permissions / status.authorization")
    Container(issuer, "Identity Issuer", "Go / X.509", "短命証明書発行")
    Container(np, "Node Proxy", "Go DaemonSet", "ローカル認証・L4認可・mTLS")
    Container(cni, "CNI / NetworkPolicy", "Linux networking", "隔離と公開egress制御")
    Container(runtime, "Session Pod", "gVisor", "非信頼agent・Codex・Shell")
    ContainerDb(pvc, "Session PVC", "PVC", "履歴・ワークツリー")
}
Rel(user, api, "HTTPS/SSE")
Rel(api, db, "永続化")
Rel(api, broker, "認証・更新")
Rel(broker, chatgpt, "認証")
Rel(api, kube, "希望状態")
Rel(controller, kube, "reconcile")
Rel(controller, session, "実効認可・失効")
Rel(kube, session, "CRD管理")
Rel(np, kube, "Pod・認可参照")
Rel(issuer, kube, "TokenReview・身元・認可")
Rel(np, issuer, "証明書要求")
Rel(api, cni, "対象Session宛の通常TCP接続")
Rel(cni, np, "制御TCPの透過捕捉・送信元UIDと元宛先")
Rel(np, runtime, "mTLS経由の制御接続と隔離された最終区間")
Rel(runtime, pvc, "専用データ")
Rel(runtime, cni, "公開egress")
Rel(cni, chatgpt, "推論")
Rel(cni, github, "既存Git経路")
Rel(cni, web, "公開宛先への通信")
```

Policy StoreはCodexSession内の論理機能であり、独立Pod/CRDではない。GitHub/Web/Modelの専用Proxyは基本構成に含めない。

## C4 Level 3-A: Session Pod

```mermaid
C4Component
title Level 3-A: Session Pod
Container(np, "Node Proxy", "Go", "認可済み制御経路")
Container(cni, "CNI / NetworkPolicy", "Linux", "隔離・公開egress")
ContainerDb(pvc, "Session PVC", "PVC", "履歴とワークツリー")
Container_Boundary(runtime, "Session Pod - Untrusted") {
    Component(agent, "runner-agent", "Go", "双方向制御接続、イベント、認証更新")
    Component(codex, "Codex App Server", "Codex", "会話・実行・短命Access Token")
    Component(workspace, "Workspace Adapter", "Git/filesystem", "Gitと作業領域")
    Component(shell, "Shell / Tools", "Process", "ビルド・テスト・Web")
}
Rel(np, agent, "隔離経路")
Rel(agent, codex, "stdio JSON-RPC")
Rel(codex, workspace, "Git操作")
Rel(codex, shell, "コマンド実行")
Rel(workspace, pvc, "読み書き")
Rel(agent, pvc, "履歴")
Rel(codex, cni, "推論")
Rel(workspace, cni, "Git通信")
Rel(shell, cni, "公開通信")
```

短命ChatGPT Access Tokenは明示的例外。管理用Token・Refresh Token・CA鍵・DB資格情報・ServiceAccount Tokenは配置しない。既存Git認証が必要な場合のみ最小権限の例外とする。

## C4 Level 3-B: Runner API

```mermaid
C4Component
title Level 3-B: Runner API
Container(client, "Mobile/Web Client", "Web", "会話")
Container(kube, "Kubernetes API", "Kubernetes", "CodexSession")
ContainerDb(db, "Conversation Store", "libSQL", "会話・実行状態")
Container(np, "Local Node Proxy", "Go", "捕捉された制御TCPの中継")
Container(cni, "CNI / Host interception", "Linux", "送信元Podと元宛先を結合")
Container(broker, "Existing Auth Broker", "Go", "ChatGPT認証")
Container_Boundary(api, "Runner API") {
    Component(auth, "Auth Middleware", "Go", "認証・所有権")
    Component(conversation, "Conversation / Message API", "HTTP", "冪等受付")
    Component(queue, "Queue Worker", "Go", "FIFO claim")
    Component(coordinator, "Session Coordinator", "Go", "Pod UIDに固定する双方向制御")
    Component(policy, "Permission Manager", "Go", "ユーザー認可済み権限")
    Component(events, "Event Gateway", "Go/SSE", "イベント検証")
    Component(approval, "Approval API", "HTTP", "承認・拒否")
    Component(store, "Conversation Repository", "Go", "永続化")
}
Rel(client, auth, "HTTPS")
Rel(auth, conversation, "認可済み要求")
Rel(auth, policy, "権限設定")
Rel(auth, approval, "承認")
Rel(conversation, store, "会話・Message・Run")
Rel(queue, store, "claim")
Rel(queue, coordinator, "実行開始")
Rel(policy, coordinator, "希望権限")
Rel(coordinator, kube, "CodexSession更新・対象UID取得")
Rel(coordinator, cni, "対象Session宛のTCP接続")
Rel(cni, np, "透過捕捉")
Rel(coordinator, broker, "Access Token取得・更新")
Rel(approval, coordinator, "承認結果")
Rel(coordinator, events, "同一制御接続のイベント")
Rel(events, store, "永続化")
Rel(events, client, "SSE")
Rel(store, db, "保存")
```

## C4 Level 3-C: Node Proxy

```mermaid
C4Component
title Level 3-C: Node Proxy
Container(api, "Runner API", "Go", "同一ノード")
Container(cni, "CNI / Host interception", "Linux", "TCPフローとPod UIDを結合")
Container(kube, "Kubernetes API", "Kubernetes", "ライブPodとCodexSession認可")
Container(issuer, "Identity Issuer", "X.509/SPIFFE", "短命証明書")
Container(peer, "Destination Node Proxy", "Go", "独立受信認可")
Container(runtime, "Local Session Pod", "gVisor", "隔離された受信先")
Container_Boundary(np, "Node Proxy") {
    Component(listener, "Traffic Interceptor / TCP Listener", "TCP", "捕捉フロー・元宛先とPod UIDを検証")
    Component(identity, "Identity Resolver", "Go", "Pod UID・配置を照合")
    Component(cert, "Certificate Manager", "Go", "証明書・秘密鍵管理")
    Component(authz, "Authorization Engine", "Go", "Identity・方向・期限")
    Component(transport, "mTLS Transport", "TLS 1.3", "相互認証")
    Component(audit, "Audit Logger", "Go", "監査")
}
Rel(api, cni, "対象Session宛TCP")
Rel(cni, listener, "信頼された捕捉経路・元宛先")
Rel(listener, identity, "検証した接続元")
Rel(identity, kube, "Pod・所有関係")
Rel(identity, authz, "Identity")
Rel(identity, cert, "ワークロード")
Rel(cert, issuer, "Attestation・CSR")
Rel(authz, kube, "実効認可")
Rel(authz, transport, "許可")
Rel(cert, transport, "証明書")
Rel(transport, peer, "mTLS")
Rel(transport, runtime, "受信認可後の隔離経路")
Rel(authz, audit, "認可結果")
Rel(transport, audit, "接続・終了")
```

## Deployment View: 複数ノード

```mermaid
flowchart TB
    Client["Mobile / Web Client"]
    subgraph K8s["Kubernetes Cluster"]
        subgraph Management["管理・認証領域（配置は例示）"]
            C["Controller"]
            K["Kubernetes API"]
            CR[("CodexSession CRD")]
            I["Identity Issuer"]
            CA[("CA署名用Secret")]
            TLS[("Issuer HTTPS Secret")]
            DB[("Conversation Store")]
            B["既存Auth Broker"]
            AUTH[("暗号化済みChatGPT認証・暗号化鍵")]
        end
        subgraph A["Worker Node A"]
            API["Runner API"]
            Capture["CNI / カーネル TCP透過捕捉"]
            NA["Node Proxy A"]
            API -->|"対象Session宛TCP"| Capture --> NA
        end
        subgraph N["Worker Node B"]
            NB["Node Proxy B"]
            F["CNI / ホスト側通信制御"]
            subgraph Sandbox["非信頼領域"]
                P["Session Pod A / gVisor"]
                Q["Session Pod B / gVisor"]
                PV[("Session PVC A")]
                QV[("Session PVC B")]
                P --- PV
                Q --- QV
            end
            NB -->|"隔離された受信経路"| F
            F --> P
            P -->|"公開egress"| F
            Q -->|"公開egress"| F
        end
        API --> DB
        API --> B
        B --- AUTH
        API --> K
        C --> K
        K --- CR
        I --> K
        I --- CA
        I --- TLS
        NA --> I
        NB --> I
        NA --> K
        NB --> K
        NA <-->|"TLS 1.3 / Runner API と SessionのIdentity"| NB
        F --> E["既存CNI・ルーティング・NAT等"]
    end
    Client -->|"HTTPS/SSE"| API
    E --> G["GitHub"]
    E --> W["公開Web・パッケージ"]
    E --> O["ChatGPT / Codex Backend"]
    B -->|"既存認証"| O
```

Session A/B間およびSessionから管理サービスへの新規接続は禁止。公開egressではNode Proxy間のmTLSを通過しない。物理的な出口は既存クラスタ構成に従う。

## Deployment View: 単一ノード

```mermaid
flowchart TB
    subgraph N["単一 Worker Node"]
        API["Runner API"] -->|"対象Session宛TCP"| S["CNI / カーネル透過捕捉"]
        S --> NP["Node Proxy（1 Pod）"]
        NP -->|"同一ノードmTLS・送信認可・受信認可"| NP
        NP -->|"隔離経路"| P["Session Pod / gVisor"]
        I["Identity Issuer"] -->|"証明書"| NP
        K["Kubernetes API / CodexSession"] -->|"認可"| NP
        P --> F["CNI / ホスト側通信制御"]
    end
    F --> E["既存外向きネットワーク"]
    E --> X["GitHub・公開Web・ChatGPT"]
```

同一ノードでも認証・認可を省略しない。自己ノードへのmTLS接続を使う。Node Proxy停止時は制御経路を直接接続に切り替えない。

## シーケンス: Workload Identityと実効認可

```mermaid
sequenceDiagram
    participant C as Controller
    participant K as Kubernetes API / CodexSession
    participant F as CNI
    participant N as Node Proxy
    participant I as Identity Issuer
    C->>K: Pod・専用ServiceAccount作成
    K-->>C: Pod UID・配置
    C->>K: status.authorization登録
    F->>F: UID・veth・接続世代を結合して隔離
    N->>K: ライブなPod・実効認可を取得
    N->>N: 秘密鍵とCSR生成
    N->>I: Audience限定Token・CSR
    I->>K: TokenReview・Pod/Node/SA・認可検証
    K-->>I: 検証情報
    I-->>N: 短命X.509証明書
    N->>N: 証明書と秘密鍵をPod外に保持
    Note over C,N: 隔離・認可・Identityが整うまでReadyにしない
```

## シーケンス: 会話と認証更新

```mermaid
sequenceDiagram
    actor U as User
    participant A as Runner API
    participant D as Conversation Store
    participant K as Kubernetes API / Controller
    participant B as Existing Auth Broker
    participant CF as CNI / Host TCP Capture
    participant N1 as Source Node Proxy
    participant N2 as Destination Node Proxy
    participant R as runner-agent
    participant X as Codex App Server
    participant F as CNI / Host Egress
    participant O as ChatGPT Backend
    U->>A: メッセージ
    A->>D: 永続化・FIFO claim
    A->>K: SessionをActiveへ
    K-->>A: Ready・対象Pod UID
    A->>CF: 対象Session IP・ポートへのTCP接続
    CF->>N1: 透過捕捉・実送信元UIDと元宛先
    N1->>N1: 実接続元の認証・送信認可
    N1->>N2: TLS 1.3相互認証
    N2->>R: 受信認可済み双方向制御接続
    A->>B: 対象ユーザーのAccess Token取得
    B-->>A: 短命Access Token
    A->>R: 同じ制御接続でTokenと実行指示
    R->>X: chatgptAuthTokens・stdio JSON-RPC
    X->>F: 推論要求
    F->>O: 既存サブスクリプション認証
    O-->>X: 推論ストリーム（egress経由）
    X-->>R: Token更新要求
    R-->>A: 元の制御接続で更新要求
    A->>B: 対象Session認可・Token更新
    B-->>A: 短命Access Token
    A->>R: 元の制御接続で更新応答
    R->>X: 更新応答
    X-->>R: イベント・完了
    R-->>A: 元の制御接続でイベント
    A->>D: 検証・永続化
    A-->>U: SSE
```

図中のRunner APIとrunner-agent間のメッセージはすべて確立済みNode Proxy経路を通る。Refresh Tokenは渡さない。

## シーケンス: 公開egress

```mermaid
sequenceDiagram
    participant X as Session Pod
    participant F as CNI / Host Egress
    participant G as GitHub
    participant W as Public Web
    participant O as ChatGPT Backend
    X->>F: 外部接続
    F->>F: 内部・管理宛先拒否、公開宛先判定
    alt 既存Git認証経路
        F->>G: Git・PR（既存権限）
        G-->>X: 結果（egress経由）
    else Web・パッケージ
        F->>W: 公開通信
        W-->>X: 取得結果（egress経由）
    else 推論・既存ツール連携
        F->>O: ChatGPT通信
        O-->>X: 結果（egress経由）
    end
```

GitHub連携がChatGPT側のツール経由である場合、GitHubへの直接接続ではなくChatGPT側が処理する。実際の経路は受入試験で識別する。

## シーケンス: 権限失効・停止

```mermaid
sequenceDiagram
    participant A as Runner API
    participant C as Controller
    participant K as Kubernetes API / CodexSession
    participant N as Node Proxy
    participant I as Identity Issuer
    A->>K: Suspend/Delete要求
    C->>K: 旧Pod UIDの認可失効・version更新
    N->>K: 認可再検証
    N->>N: 新規拒否・既存接続切断
    I->>K: 発行時の認可再検証
    I->>I: 失効UIDの発行拒否
    C->>K: Pod削除
    N->>N: ルート・鍵破棄
    Note over C,K: PVC・会話履歴を保持
```

## 図の整合性と保証範囲

- 独立SessionPolicy CRDと専用外部サービスProxyを配置しない。
- 管理経路のmTLS終端はNode Proxy。Runner APIのTCP制御接続はCNIが設定したカーネル側で透過捕捉し、ローカル区間はOS/CNIで隔離する。Runner APIとNode Proxy間にUnix Domain Socketや専用hostPath共有を設けない。
- 公開egressは許可するため、外部へのデータ送信や短命Access Token窃取・再利用を完全には防げない。
- 既存のGitHub実効権限を超える操作認可は保証しない。
- C4図の表示はMermaidの対応状況に依存する。[Mermaid C4 diagrams](https://mermaid.js.org/syntax/c4.html)
