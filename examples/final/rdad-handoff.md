# RDAD handoff

Format version: 1
RDAD version: 0.4-draft+6252c2f5b624b61ac754f458523a97691df8ceb3

## Goal

利用者向けの通知設定を確認する。起点は [開発依頼](https://example.invalid/sample/portal/issues/7)。

## Scope

通知設定の表示と保存を検証する。対象環境は Linux/Web。

## Baseline

初回確認では個別設定が再読み込み後に消えた。再現条件は [記録](https://example.invalid/evidence/baseline) を参照。

## Authority

所管者が Gate を判断する。検証担当は承認済みの条件で結果を確認する。

## Gates

- Contract Gate は承認済み。
- Plan Gate は所管者の判断待ち。

## Evidence

- [PC 幅](https://example.invalid/evidence/desktop)
- [390px 幅](https://example.invalid/evidence/mobile)
- [独立検証の結果](https://example.invalid/evidence/verification)

## Repository

`sample/portal` の `main`。検証対象 commit は [候補](https://example.invalid/sample/portal/commit/0123456789abcdef0123456789abcdef01234567) を参照。

## Completion

再読み込み後の設定保持を独立検証し、所管者が受け入れた時点で完了する。
