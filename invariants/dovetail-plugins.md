# 隐含不变量清单：dovetail-plugins

覆盖范围：plugins/alcove/{cloister,daily,dovetail}（Go 边车部分，这些插件在本仓库里没有 TS 源码）、plugins/gatehouse/cloister、sdk/、registry/、tools/。
不包括 bundles/daily-tools。基线提交是 `5dee71f`。

状态取值：
- **已证明**：Z3 证明，或忠实形式化之后的完整证明。
- **反例**：在真实代码上稳定复现。
- **仅测试未证伪**：随机测试、穷举了选定的边界域、模糊测试或有界模型检查，都没有发现反例，但不算证明。
- **未处理**。

运行方式：
- 正常测试：`go test -run TestInvariant ./plugins/... ./registry/... ./sdk/...`（含转正的反例测试）。建议加 `-race`。
- 反例测试：修好的已移到不带构建标签的 `*_invariant_fixed_test.go`，随正常测试运行。仍在 `invariants_cex` 标签下的只剩
  `plugins/alcove/dovetail/sidecar/semver_invariant_cex_test.go` 里 DV-5 针对第三方库 Masterminds `Compare` 本身的断言：
  `go test -tags invariants_cex -run TestInvariantCex ./plugins/alcove/dovetail/sidecar/`，预期失败。
- 证明与模型：见 `invariants/proofs/dovetail-plugins/{lease,semver}/README.md`。

## 汇总

| 状态 | 数量 |
|---|---|
| 已证明 | 1（DV-1） |
| 已修复（反例测试转正） | 10（CL-3、CL-6、DY-4、DV-4、DV-5、RG-9、PK-2、SDK-4、SDK-5、GH-4；DV-5 只修了商店一侧，见该行） |
| 反例 | 0 |
| 仅测试未证伪 | 27 |
| 未处理 | 6（见末尾） |

## Cloister 插件（plugins/alcove/cloister）

| id | 不变量 | 来源 | 方法 | 状态 | 证据 / 反例摘要 |
|---|---|---|---|---|---|
| CL-1 | 只经事件流处理时，本机可写（LeaseToken≠""）当且仅当最后一条 held/released 事件是"本设备持有并带 token" | workspaces.go:588 leaseChanged | 400 条随机事件序列跑真实 `leaseChanged` | 仅测试未证伪 | `TestInvariantLeaseViewFollowsLastEvent` |
| CL-2 | 别人持有的租约永远不会让本机可写（只看事件流） | workspaces.go:588-615 | 同上，每步都检查 | 仅测试未证伪 | 同上 |
| CL-3 | 本地单写者：所有消息处理完时本机可写 ⇒ 没有其他设备或云端任务持有租约。租约+切换状态模型覆盖 acquire 响应延迟、事件流、续约、派给云端任务再归还、另一设备接管、惰性过期 | workspaces.go:418/457 acquire、:588 leaseChanged、:657 renewAll、:1246 LaunchHook；sync 服务 issueLease/notifyLease | TLA+ `LeaseView.tla`，TLC 穷举（MaxGen=4）；反例回到真实代码复现 | **已修复（反例测试转正）**（中） | 修法：OrgWS.leaseFresh 记住已处理的最大 generation，丢弃更旧的 acquire 响应和事件。证据：`lease_invariant_fixed_test.go` 的 `TestInvariantCexStaleAcquireResponse`；`LeaseViewFixed.cfg`/`LeaseViewFixedDeep.cfg`（MaxGen=8，168297 个状态）无错误。原反例：acquire 的响应晚于后续 lease.changed 到达，被无条件写回旧 token：B 持有第 2 代时本机 token 仍是 "lt-1"，LaunchHook 不注入 PRECINCT_READ_ONLY。修法模型 `LeaseViewFixed.cfg`（按 generation 丢弃旧消息）在 MaxGen=6 下无错误，23373 个状态 |
| CL-5 | org.notify 队列：同 id 至多一份且是最新内容；非 clear 条目不超过 200，超出先丢最旧的；clear 永不丢且相对次序不变；Seq 严格递增 | notify.go:40 post、:73 flushNotices | 3000 步随机操作 | 仅测试未证伪 | `TestInvariantNoticeQueue` |
| CL-6 | refresh token 每次轮换"先落盘再用"：内存里正在用的 org_token 对应的 refresh token 一定已经在磁盘上 | README.md:14；core.go:445 authToken（:487 applyGrant 在 :488 save 之前） | 真实代码 + 让 save 失败（state.json.tmp 是目录） | **已修复（反例测试转正）**（中，触发条件少见） | 修法：save 失败时记下 grantUnsaved，新 refresh token 留在内存（它是 Cloister 唯一还认的），在它落盘成功之前 authToken 先重试保存、失败就报错，不交出新的 org_token；加入组织（adoptGrantLocked）同样处理。证据：`lease_invariant_fixed_test.go` 的 `TestInvariantCexRefreshTokenUsedBeforePersisted`。原反例：第一次 authToken 报错；第二次直接返回新 org_token，err=nil；磁盘上仍是已作废的 rt-1。重启后 Refresh 401 → wipe（DeviceState=""）。`TestInvariantCexRefreshTokenUsedBeforePersisted` |
| CL-7 | safeDir(d) 通过 ⇒ RemoveAll(d) 不会删到家目录里的内容，且 d 不是符号链接 | workspaces.go:213 safeDir；退出组织时由 removeDirs 删除 | 3000 个随机路径（经符号链接祖先、指向家目录的链接、".."），每个都在全新目录树里真的 RemoveAll，以此为判据 | 仅测试未证伪 | `TestInvariantSafeDirProtectsHome` |

## Daily 插件（plugins/alcove/daily/internal/host）

| id | 不变量 | 来源 | 方法 | 状态 | 证据 / 反例摘要 |
|---|---|---|---|---|---|
| DY-1 | 同一日程的同一次发生（id + UTC 时刻）至多触发一次，包括引擎在收到 schedule.fired 前用不同时区写法重发 | engine.go:273 setLocked、:294 occurrence、:627 fireLocked | 30 个种子 × 120 步，假时钟，随机 sync/重发/推进/step，-race | 仅测试未证伪 | `TestInvariantScheduleFiresOncePerOccurrence` |
| DY-2 | step(now) 之后副本里没有 At≤now 的日程（准时触发） | engine.go:485 step | 同上 | 仅测试未证伪 | 同上 |
| DY-3 | 输入信箱：返回 nil 的 id 在积压里恰好一条且已落盘；从没成功过的 id 不在积压里；顺序等于各 id 第一次成功的顺序 | host.go:303 Input | 随机 id 序列 + 随机落盘失败，比对内存和磁盘 | 仅测试未证伪 | `TestInvariantInputOncePerID` |
| DY-4 | 交付物摘要截断后仍是合法 UTF-8，且是原文按字符的前缀 | panel.go:166-167 | 真实代码 | **已修复（反例测试转正）**（低） | 修法：panelDeliverable 与 lark.go clipBytes 改用 clipUTF8，按字节上限截断但退回到字符边界。证据：`panel_invariant_fixed_test.go` 的 `TestInvariantCexDeliverableSummaryCutsARune`、`TestInvariantClipUTF8IsLongestRunePrefix`。原反例：100×"答"（300 字节）被截到 200 字节，末尾半个字符，JSON 里变成 U+FFFD。`TestInvariantCexDeliverableSummaryCutsARune`。lark.go:452 clipBytes 的 `s[:500]` 是同样写法 |

## Dovetail 商店（plugins/alcove/dovetail/sidecar/market.go）

| id | 不变量 | 来源 | 方法 | 状态 | 证据 / 反例摘要 |
|---|---|---|---|---|---|
| DV-1 | 版本比较是全预序（自反、反对称、传递、完全；构建元数据不同的版本相等） | market.go:296 best、:343 newer，经 Masterminds Compare | Z3：预发布标识符比较以及长度≤4 的标识符序列全部 unsat；Go：3376 个版本（含 uint64 边界和溢出的数字）共 11,397,376 对，按"排序 + 相等类"检查 | **已证明**（Z3 部分为忠实形式化，抽象说明见 semver/README.md；Go 部分是选定域上的穷举） | `prerelease_order.py` P1/P2；`TestInvariantCompareTotalPreorder` |
| DV-2 | Alcove 接受的商店不会藏：alcoveSatisfies(v,r) ⇒ inRange(v,r) | market.go:330 inRange；Alcove pkg.go:355 satisfies | 60 个版本 × 120 个范围边界域穷举（7210 对） | 仅测试未证伪 | `TestInvariantMarketNeverHidesWhatAlcoveAccepts` |
| DV-3 | best()：fit 是 runs() 为真的版本里的最大者，newest 是全部有效版本里的最大者，fit≤newest，结果与版本顺序无关 | market.go:296 | 3000 组随机索引条目，打乱顺序重算 | 仅测试未证伪 | `TestInvariantBestIsMaximal` |
| DV-4 | runs(v) ⇒ Alcove 安装时接受 v（注释："this only keeps the page from offering what it would refuse"） | market.go:314-341 | 同一边界域穷举 + 真实 best() | **已修复（反例测试转正）**（中） | 修法：inRange 按 node-semver（不含预发布）的规则求值（sidecar/semver.go，移植自 node-semver 的 Range），npm 不接受的范围沿用 Alcove 的 Masterminds + 预发布规则。Alcove 自己的 Satisfies 有几类写法与 npm 不一致（precinct-alcove CEX-PKG-2：~0.0.0、带运算符的 *、预发布遇 >1.1），这里以 npm 为准。证据：`semver_invariant_fixed_test.go` 的 `TestInvariantCexRunsImpliesAlcoveAccepts`、`TestInvariantInRangeMatchesNodeSemver`（87040 对与 node-semver 7.8.5 逐一一致，含 validRange）。原反例：Alcove 是预发布版（如 0.4.1-dev，开发构建默认是 0.1.0-dev）时，host ">=0.4.0" 被商店判为可装，Alcove 的 npm 规则拒绝。边界域里有 1605 对不一致。`TestInvariantCexRunsImpliesAlcoveAccepts` |
| DV-5 | 数字预发布标识符按数值比较（SemVer §11.4.1） | Masterminds version.go:709 ParseUint | Z3 C1（sat）+ 真实代码 | **已修复（反例测试转正）**（低；市场侧） | 修法：best()/newer() 改用 compareVersions，数字预发布标识符按任意长度的数值比较。证据：`semver_invariant_fixed_test.go` 的 `TestInvariantMarketComparesNumericPrereleaseByValue`。原 cex 测试的第一条断言针对第三方库 Masterminds 的 Compare 本身，改不了，仍留在 `semver_invariant_cex_test.go`。原反例：`1.0.0-99999999999999999999` 被判为大于 `1.0.0-100000000000000000000`，best() 把它当最新。`TestInvariantCexNumericPrereleaseBeyondUint64` |

## 注册表（registry/）

| id | 不变量 | 来源 | 方法 | 状态 | 证据 / 反例摘要 |
|---|---|---|---|---|---|
| RG-1 | 包签名往返成立；摘要或签名任一比特翻转都失败；换成其他受信公钥也失败 | signing.go:129 SignPackage、:149 VerifyPackage | testing/quick 300 例 | 仅测试未证伪 | `TestInvariantPackageSignatureRoundTrip` |
| RG-2 | 公钥编码往返（容忍 "ed25519:" 前缀和空白）；KeyID 只取决于公钥字节 | signing.go | 随机 | 仅测试未证伪 | `TestInvariantPublicKeyRoundTrip` |
| RG-3 | Canonical 幂等，与键顺序、空白、转义写法无关 | signing.go:164 | 随机 JSON | 仅测试未证伪 | `TestInvariantCanonicalIdempotent` |
| RG-4 | 索引 Sign→Save→Load/LoadDir→Verify 往返成立，内容不变；验证过的索引不重签直接再存（mirror 的路径）仍能验证 | index.go:43 UnmarshalJSON（保留 rawPlugins）、:118 Sign、:131 Verify | 确定性用例 | 仅测试未证伪 | `TestInvariantIndexRoundTrip` |
| RG-5 | 签名不可绕过：篡改后的 index.json 只要还能通过 Verify，解码出的 (schemaVersion, plugins, signedAt) 就和原来完全相同 | index.go、signing.go:195 VerifyIndex | 30000 次随机字节变异 + 12 种结构化变异（大小写变体键、`ſ` 折叠、重复键、未知字段、转义、空白）；另有原生 fuzz 目标 | 仅测试未证伪 | `TestInvariantIndexTamperRandom`/`Structured`，`FuzzInvariantIndexTamper`（本环境里这个 fuzz 目标吞吐异常低，不计入证据） |
| RG-6 | schemaVersion 不在 [1, 2] 时即使签名正确也被拒绝 | index.go:132 | 边界值 0、-1、3、99 | 仅测试未证伪 | `TestInvariantSchemaVersionGate` |
| RG-7 | 不同包名展平成同一个文件名时必被 Add 拒绝；同名包的不同版本文件名互不相同 | pkgfile.go:219 FileName；index.go:139 Add | 小字母表上的名字（含作用域）× 3 个版本，穷举 | 仅测试未证伪 | `TestInvariantFileNameCollisionsRejected` |
| RG-8 | mirror 往返：源仓库能通过 verify 时，mirror 返回 nil 的产物用同一组公钥（重签时再加镜像公钥）也能通过 verify，sha 不变；镜像的镜像也能通过 | cli/main.go:198 publish、:326 walk、:450 mirror | 12 轮随机 publish→mirror→verify→mirror；非规范 URL 不带 -key 必须失败，带 -key 时需要两把公钥 | 仅测试未证伪 | `TestInvariantMirrorRoundTrip`、`TestInvariantMirrorRewrittenVerifies` |
| RG-9 | 同上（RG-8）对任意受信签名的索引成立 | cli/main.go:471 owner 检查只比包名 | 真实代码 | **已修复（反例测试转正）**（低） | 修法：mirror 的 owner 检查同时记包名和 SHA256，同一个 name@version 以不同内容出现两次时报错拒绝；内容相同的重复条目照常镜像。证据：`mirror_invariant_fixed_test.go` 的 `TestInvariantCexMirrorDuplicateVersionOverwrites`、`TestInvariantMirrorDuplicateSameContents`。原反例：索引里同一个 name@version 出现两次，内容不同、URL 不同：源仓库能验证，mirror 静默覆盖并返回 nil，产物 verify 失败（"contents do not match the index"）。`TestInvariantCexMirrorDuplicateVersionOverwrites` |
| PK-1 | Alcove ArchivePath 接受的规范条目（无空段），Dovetail Read 映射到同一个包内路径 | pkgfile.go:65 Read；Alcove pkg.go:466 ArchivePath | 路径段字母表深度≤4 穷举，184 条被接受的路径 | 仅测试未证伪 | `TestInvariantReadAgreesWithAlcoveOnAcceptedPaths` |
| PK-2 | 发布端（pack/publish 的 Read+Lint）接受的 alcove 包，Alcove 安装时也接受 | pkgfile.go:86-99（:93-96 去掉任意首段） | 真实代码 + Alcove ArchivePath 原样复制 | **已修复（反例测试转正）**（低） | 修法：Read 读完 package.json 后，对带 alcove 声明的包按 Alcove ArchivePath 的规则检查每个条目（必须在 package/ 下；不含反斜杠、":"、".."、空段；只允许普通文件和目录），不合规整包拒绝；对所有包拒绝含 ".." 段的条目。Gatehouse/纯 dsh 包仍按 npm 的方式去掉任意首段。证据：`pkgfile_invariant_fixed_test.go` 的 `TestInvariantCexReadAcceptsWhatAlcoveRefuses`、`TestInvariantReadKeepsNonAlcovePackages`。原反例：5 类：顶层目录不是 package/；`package/../../evil` 被当成 evil；反斜杠；FIFO 条目被静默跳过；`package//package.json` 在 Alcove 那边成了 "/package.json"，于是"没有 package.json"。`TestInvariantCexReadAcceptsWhatAlcoveRefuses` |

## SDK（sdk/alcove-plugin-go）

| id | 不变量 | 来源 | 方法 | 状态 | 证据 / 反例摘要 |
|---|---|---|---|---|---|
| SDK-1 | Serve 对任意字节流不 panic，最终返回，并关闭 Done；之后 Call 返回 ErrClosed；交给 Notify 的 method 非空 | jsonrpc/conn.go Serve | 原生 fuzz 25 秒 56 万次执行 + 3000 条随机 token 流 | 仅测试未证伪 | `FuzzInvariantServe`、`TestInvariantServeRandomBytes` |
| SDK-2 | 请求-响应配对：并发、可取消的 Call 拿到的一定是自己参数的回显；结束后两端 pending 表都为空 | conn.go Call/Serve | 2000 个并发调用，其中约 1/4 在等待响应时被取消，-race -count=5 | 仅测试未证伪 | `TestInvariantCallPairing` |
| SDK-3 | 错误编解码：*Error 的 code/message/data 原样到达对端；普通 error 变成 CodeInternal；未知方法得到 MethodNotFound | conn.go answer | 确定性用例 | 仅测试未证伪 | `TestInvariantErrorCodec` |
| SDK-4 | 对端发来 id 匹配的响应帧，对应的 Call 就会结束 | conn.go:115-117（整帧 Unmarshal 失败即丢弃） | 真实代码 | **已修复（反例测试转正）**（低） | 修法：严格解码失败的帧若是响应（有 id、无 method），由 salvageResponse 交给对应的 Call；error 不是合法错误对象时得到 CodeInternal 错误。证据：`conn_invariant_fixed_test.go` 的 `TestInvariantCexMalformedErrorHangsCall`。原反例：`"error":"boom"`、code 为字符串或小数时整帧被丢，Call 一直等到 ctx 截止，没有截止就永久挂起。`TestInvariantCexMalformedErrorHangsCall` |
| SDK-5 | 取消一个 Call 不影响连接上的其他调用，除非写操作真的被卡住（注释所述设计） | conn.go:242-256 | 真实代码，writer 写完后取消 ctx | **已修复（反例测试转正）**（中） | 修法：ctx 截止时不立刻关流，后台等写完成，abortGrace（250ms）后仍未完成才当作卡住关流；写已完成则保留连接。"写卡住时关流"的设计保留（只是晚 250ms）。证据：`conn_invariant_fixed_test.go` 的 `TestInvariantCexCancelAfterWriteAbortsStream`；`conn_test.go` 的 `TestCallDeadlineWhilePeerNotReading` 仍通过。原反例：写已经完整送达、sent 还没被选中时 ctx 被取消，select 选中 ctx.Done，abort() 关掉整条 stdio，64/64 次复现。`TestInvariantCexCancelAfterWriteAbortsStream` |
| SDK-H1 | 插件发出的第一个主机调用帧一定在 hello 响应帧之后（Ready 里立即调主机也一样） | plugin.go:234-251（Then.After）、host.go:11 | 200 次，-race | 仅测试未证伪 | `TestInvariantHostCallsFollowReady` |
| SDK-H2 | protocol≠1（含 0、2、-1、1.5、"1"）的 hello 得到 InvalidParams，不调 Ready，之后的请求不被处理 | plugin.go:234-241 | 确定性用例 | 仅测试未证伪 | `TestInvariantProtocolMismatchRejected` |
| SDK-H3 | hello 之前到达的请求不被拒绝，握手完成后才进入处理器，并拿到结果 | plugin.go:252-261 | 50 次 | 仅测试未证伪 | `TestInvariantRequestsBeforeHelloWait` |

## Gatehouse 插件（plugins/gatehouse/cloister/sidecar/main.go）

| id | 不变量 | 来源 | 方法 | 状态 | 证据 / 反例摘要 |
|---|---|---|---|---|---|
| GH-1 | Resolve 状态映射 fail-closed：只有能解析的 2xx 才成功；Unauthenticated 只来自 401 且不是 "service secret"；PermissionDenied 只来自 403；其余（含网络错误）都是 Unavailable；不跟随 3xx | main.go:147-180 | 状态码 100..599 × 6 种响应体穷举 + 网络错误 | 仅测试未证伪 | `TestInvariantResolveStatusMapping` |
| GH-2 | 生产方/消费方一致：对 Gatehouse 真实会产生的审计记录，toCloister 的输出满足 Cloister audit-record.schema.json 的全部约束，reason 只含 ':' 之前的代码 | main.go:230 toCloister；precinct-cloister contracts/v1/audit-record.schema.json、common.schema.json | 20000 条随机记录，request_id 按 Gatehouse newID() 的格式 | 仅测试未证伪 | `TestInvariantAuditRecordsMatchSchema` |
| GH-3 | Write 分批：每批 1..500 条，按顺序把每条可映射的记录各发一次，accepted 等于各批之和 | main.go:304 | 40 轮，每轮最多 1700 条，含坏行 | 仅测试未证伪 | `TestInvariantWriteBatches` |
| GH-4 | Resolve 成功 ⇒ 返回的上下文满足 gateway-context 契约的必需字段（组织模式 fail-closed） | main.go:158-176；gatehouse-plugin-go Unavailable 注释"org mode fails closed" | 真实代码 | **已修复（反例测试转正）**（中） | 修法：Resolve 对 2xx 响应按 gateway-context 契约检查必需字段（tenant、user、data_class 枚举、allowed_groups、byo_api.enabled、policy_version≥1、expires_at），缺了返回 Unavailable，其余行为不变。证据：`gatehouse_invariant_fixed_test.go` 的 `TestInvariantCexResolveFailsOpenOnEmptyContext`、`TestInvariantResolveRequiresContractFields`。原反例：2xx 响应体为 `{}`、`null` 或 `{"tenant":"t"}` 时返回空上下文，err=nil。Gatehouse 侧 convert() 把 data_class 默认成 internal，Scope.AllowsModel 在 groups/models 都为空时返回 true，等于放行任意模型。`TestInvariantCexResolveFailsOpenOnEmptyContext` |

## 未处理

| 项目 | 原因 |
|---|---|
| Cloister 增量同步（段不丢不重、保序、离线强制切换后云端优先：ReplicaLogPush 的 offset_conflict） | 要搭一套 sync 服务替身来模拟分段和 offset，时间不够；只读过代码，没有形式化 |
| 退出组织后 token 失效（leave/wipe 之后不再有调用带旧 org_token） | 同上，需要 SSE + HTTP 的组合替身；CL-6 已经覆盖了 token 持久化的一部分 |
| Daily 空闲退出 | 涉及引擎进程生命周期与 Launch 回调，没写 |
| Gatehouse 毒批：一条记录 schema 不合法会让 Cloister 整批 400，Gatehouse 无限重试同一批 | GH-2 证明正常生产方不会产生这种记录；对抗输入（超长 request_id、负的计数）没有生产方来源，只作风险提示 |
| market.fetchAndInstall 的下载校验链（sha、size、签名、包名/版本） | 需要模拟 Alcove 主机端的安装 RPC；verify 侧的 checkPackage 已经在 RG-8/RG-9 中跑过 |
| tools/machofat、cloister readSSE | 优先级低，没有覆盖 |
