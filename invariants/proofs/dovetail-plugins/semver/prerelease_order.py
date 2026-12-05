"""DV-1 / DV-5 的 Z3 证明与反例（python3 -I prerelease_order.py，约数秒）。

建模对象：Masterminds semver v3.5.0 version.go:638 comparePrerelease 与
version.go:680 comparePrePart（dovetail market 的 best()/newer() 经 Version.Compare 用到）。

形式化映射（P1/P2）：
  一个预发布标识符抽象成三元组 (kind, n, s)：
     kind = MISSING  对应 comparePrerelease 里补位的 ""（较短的一方）
     kind = NUM      对应 strconv.ParseUint(s,10,64) 成功；n = 解析值，0 <= n <= 2^64-1
     kind = STR      对应解析失败（含超出 uint64 的纯数字串）；s = 原字符串
  comparePrePart 的分支逐条对应：
     s == o                    -> 0   （抽象里蕴含 kind 相同且值相同 -> 0，一致）
     s == "" / o == ""         -> MISSING 比任何非空小
     两者都是 STR              -> 按字符串比较（Go 的字节序；Z3 str.< 是码点字典序，
                                  对 SemVer 允许的 ASCII 字符二者相同）
     NUM 对 STR                -> NUM 小
     两者都是 NUM              -> 按整数比较，相等返回 0（"01" 与 "1" 相等：预序）
  comparePrerelease：逐段比较，第一个非 0 结果即答案；补位 "" 只能出现在尾部。
抽象掉的：major/minor/patch（逐项整数比较）、有无预发布的规则（无预发布者大）、
构建元数据（被忽略）。这几项由 Go 侧穷举测试 TestInvariantCompareTotalPreorder 覆盖。

断言：
  P1 comparePrePart 是全预序：反对称、传递（四种 <,= 组合）。      -> unsat = 已证明
  P2 comparePrerelease 在长度 <= 4 的标识符序列上是全预序。          -> unsat = 已证明
  C1 SemVer 2.0.0 §11.4.1（数字标识符按数值比较）在真实映射下不成立：
     求两个无前导零的 20/21 位数字串 a < b（按数值），Masterminds 判 a > b。-> sat = 反例
     （用整数算术编码：两者都 > 2^64-1 时按字符串比较，首字符不同时由首字符决定。）
     Go 侧复现：TestInvariantCexNumericPrereleaseBeyondUint64。
"""
import sys
from z3 import (Datatype, IntSort, StringSort, Const, Consts, If, And, Or, Not, Solver,
                Implies, sat, unsat, Length)

MAX = 2**64 - 1

Id = Datatype("Id")
Id.declare("missing")
Id.declare("num", ("n", IntSort()))
Id.declare("str", ("s", StringSort()))
Id = Id.create()


def cmp_part(x, y):
    xm, ym = Id.is_missing(x), Id.is_missing(y)
    xn, yn = Id.is_num(x), Id.is_num(y)
    xs, ys = Id.is_str(x), Id.is_str(y)
    return If(And(xm, ym), 0,
           If(xm, -1, If(ym, 1,
           If(And(xs, ys), If(Id.s(x) == Id.s(y), 0, If(Id.s(x) > Id.s(y), 1, -1)),
           If(ys, -1,            # x num, y str
           If(xs, 1,             # x str, y num
           If(Id.n(x) > Id.n(y), 1, If(Id.n(x) < Id.n(y), -1, 0))))))))


def wf_id(x, allow_missing):
    c = [Implies(Id.is_num(x), And(Id.n(x) >= 0, Id.n(x) <= MAX)),
         Implies(Id.is_str(x), Length(Id.s(x)) > 0)]
    if not allow_missing:
        c.append(Not(Id.is_missing(x)))
    return And(c)


def wf_seq(xs):
    c = [wf_id(xs[0], False)] + [wf_id(x, True) for x in xs[1:]]
    for i in range(len(xs) - 1):
        c.append(Implies(Id.is_missing(xs[i]), Id.is_missing(xs[i + 1])))
    return And(c)


def seq_cmp(xs, ys):
    res = 0
    for x, y in reversed(list(zip(xs, ys))):
        d = cmp_part(x, y)
        res = If(d != 0, d, res)
    return res


def run(name, assertions, expect):
    s = Solver()
    s.set("timeout", 120000)
    s.add(*assertions)
    r = s.check()
    ok = r == expect
    print(f"{name}: {r}  [{'OK' if ok else 'UNEXPECTED'}]", flush=True)
    if r == sat and expect != sat:
        print("   model:", s.model(), flush=True)
    return ok, s


def preorder_props(cmp, a, b, c):
    return [
        ("反对称 cmp(a,b) = -cmp(b,a)", [cmp(a, b) != -cmp(b, a)]),
        ("传递 a<b, b<c => a<c", [cmp(a, b) == -1, cmp(b, c) == -1, cmp(a, c) != -1]),
        ("传递 a=b, b<c => a<c", [cmp(a, b) == 0, cmp(b, c) == -1, cmp(a, c) != -1]),
        ("传递 a<b, b=c => a<c", [cmp(a, b) == -1, cmp(b, c) == 0, cmp(a, c) != -1]),
        ("传递 a=b, b=c => a=c", [cmp(a, b) == 0, cmp(b, c) == 0, cmp(a, c) != 0]),
    ]


def main():
    good = True
    a, b, c = Consts("a b c", Id)
    for name, props in preorder_props(cmp_part, a, b, c):
        ok, _ = run("P1 " + name, [wf_id(a, True), wf_id(b, True), wf_id(c, True)] + props, unsat)
        good &= ok
    N = 4
    A = [Const(f"A{i}", Id) for i in range(N)]
    B = [Const(f"B{i}", Id) for i in range(N)]
    C = [Const(f"C{i}", Id) for i in range(N)]
    for name, props in preorder_props(seq_cmp, A, B, C):
        ok, _ = run(f"P2(长度<={N}) " + name, [wf_seq(A), wf_seq(B), wf_seq(C)] + props, unsat)
        good &= ok

    # C1: the concrete ParseUint mapping, in integer arithmetic. x, y are the
    # values of two digit strings without leading zeros, of 20 or 21 digits.
    # Both above 2^64-1 means both are STR and compared as strings; strings of
    # decimal digits differing in the first character are ordered by that
    # character, so lead(x) > lead(y) makes Masterminds put x above y.
    from z3 import Ints
    x, y, kx, ky = Ints("x y kx ky")
    def lead_and_len(v, k):
        return Or(And(k == 20, v >= 10**19, v < 10**20), And(k == 21, v >= 10**20, v < 10**21))
    def lead(v, k):
        return If(k == 20, v / 10**19, v / 10**20)
    ok, s = run("C1 数字标识符按数值比较（期望 sat = 反例）",
                [lead_and_len(x, kx), lead_and_len(y, ky), x > MAX, y > MAX, x < y, lead(x, kx) > lead(y, ky)], sat)
    good &= ok
    if s.check() == sat:
        m = s.model()
        print(f"   反例：1.0.0-{m[x]} 数值更小，但两者都超出 uint64，按字符串比较时 Masterminds 判它更大（对比 1.0.0-{m[y]}）", flush=True)
    return good


if __name__ == "__main__":
    sys.exit(0 if main() else 1)
