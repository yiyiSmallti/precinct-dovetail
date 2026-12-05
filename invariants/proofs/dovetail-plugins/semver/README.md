# 预发布版本比较：Z3 证明与反例

```sh
python3 -I invariants/proofs/dovetail-plugins/semver/prerelease_order.py   # 约 0.5 秒，全部符合预期时退出码为 0
```

脚本前面的文档字符串写明了建模对象和映射，对象是 Masterminds semver v3.5.0 的 `comparePrerelease`（`version.go:638`）和 `comparePrePart`（`:680`）。

| 断言 | 期望 | 结果 | 含义 |
|---|---|---|---|
| P1 标识符比较：反对称，以及 4 种传递组合 | unsat | unsat | 已证明：`comparePrePart` 是全预序 |
| P2 长度不超过 4 的标识符序列：同上 | unsat | unsat | 已证明：`comparePrerelease` 在这个长度内是全预序 |
| C1 数字标识符按数值大小比较（SemVer 2.0.0 §11.4.1） | sat | sat | 反例：`1.0.0-99999999999999999999` 和 `1.0.0-100000000000000000000` |

major/minor/patch 和构建元数据不在 Z3 模型里，由 Go 侧的穷举测试覆盖：
`plugins/alcove/dovetail/sidecar/semver_invariant_test.go` 中的 `TestInvariantCompareTotalPreorder`
在 3376 个版本上检查了全部 11,397,376 对。C1 在真实代码里的复现是 `TestInvariantCexNumericPrereleaseBeyondUint64`。商店一侧已改用 `compareVersions`（sidecar/semver.go，数字标识符按任意长度的数值比较），见 `TestInvariantMarketComparesNumericPrereleaseByValue`；C1 对 Masterminds 自身的 Compare 仍然 sat。
