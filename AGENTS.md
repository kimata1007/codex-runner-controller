# Repository agent instructions

## Version selection

- Prefer the latest stable version of languages, libraries, tools, protocols, and container images when making a new choice or upgrading an existing dependency.
- Verify that the selected version is available and compatible with this repository at the time of the change.
- Pin versions explicitly. Do not use floating tags or selectors such as `latest`, unbounded version ranges, or image tags that can change over time.
- When upgrading, update the version declaration and the relevant lock/checksum files together, and mention the pinned version in the change summary.

## Gitform を使った開発

AI エージェントと開発者は、コードの設計・編集・検証に集中してください。変更をステージングし、コミットし、プッシュして PR を作る手順は、宣言に沿って機械的に処理できます。このリポジトリでは、その処理を Gitform に任せます。

開発作業の一環として Git コマンドを実行したり、GitHub を直接操作したりせず、今回の変更をどう届けるかを `.gitform/` の YAML マニフェストに書いてください。Gitform は指定されたファイルからコミットを作り、宣言されたプッシュと PR 操作を非同期で進めます。

### 作業を始める

渡された作業ディレクトリでそのまま編集してください。Gitform のためにブランチを切り替えたり、新しい worktree を作ったりする必要はありません。実行環境が linked worktree を用意している場合は、そのディレクトリで `gitform register .` を実行し、そこにある `.gitform/` にマニフェストを書いてください。

依頼から、コード変更、コミット、プッシュ、PR 作成のどこまでが必要かを確認してください。コミット先や PR のマージ先など、実行結果を左右する情報が依頼やリポジトリの指示から判断できない場合は、その点をユーザーに確認してください。

### マニフェストを書く

- 今回の変更に含めるファイルを明示してください。無関係なファイルや `.gitform/` 自体をコミット対象に含めないでください。
- コミット先には、どの worktree でもチェックアウトされていないブランチを指定してください。別の作業が使っているマニフェストやブランチを引き継ぐ場合は、ユーザーに確認してください。
- 作業中のコミットとプッシュは `pending` にしてください。編集と必要なローカル検証が済んだら、`gitform validate` でマニフェストを確認し、依頼された操作をエージェント自身が `ready` にしてください。ユーザーに `ready` の切り替えを任せる必要はありません。
- PR が依頼されている場合は、実行に移す段階で `pr` を追加し、タイトル、マージ先、必要な状態を指定してください。たとえば Draft PR なら `state: draft` を指定します。
- 実行済みのコミット宣言は書き換えず、追加の変更は新しいコミットとして宣言してください。同じファイルに別の作業の変更が混ざり、今回の変更だけを安全に切り分けられない場合は、`ready` にする前に確認してください。

コミット、プッシュ、Draft PR まで依頼されている場合の例です。ブランチ名、ファイル、メッセージ、PR のマージ先は実際の作業に合わせてください。

```yaml
version: 1
branch: feat/example
commits:
  - id: update-example
    state: ready
    message: "feat: update example"
    files:
      - src/example.go
push:
  state: ready
  remote: origin
pr:
  state: draft
  title: Update example
  base: main
```

### 開発を続ける

マニフェストを用意したら、次の開発作業に進んでください。PR の作成や CI の完了を待つために開発を止めたり、GitHub に繰り返し問い合わせたりする必要はありません。結果が必要なときは `gitform status` や `gitform events` で確認し、完了した操作と待機中の操作を区別して伝えてください。

Gitform がエラーや結果不明を報告したら、Git や GitHub の直接操作でやり直さず、状況をユーザーに伝えてください。使い捨ての worktree で作業している場合は、Gitform が依頼された操作を完了するまで worktree を残してください。

## コミットと PR の単位

- コミットは一つの意図を持つ、レビューと revert がしやすい意味のある単位に分ける。無関係な変更をまとめず、それぞれの変更内容がコミットメッセージから分かるようにする。
- PR も目的ごとに小さく分け、各コミットと PR 全体を個別にレビューしやすくする。独立して revert できる範囲を意識し、変更を細かく分けるために関連する実装、テスト、必要な文書の整合性を損なわない。
