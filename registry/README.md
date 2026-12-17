# Dovetail 市场：索引、包、签名与 CLI

实现 Dovetail SPEC 第 2 节与 PRD D1 的 CLI 部分。Alcove、Gatehouse 校验包时按本文实现，不引用这里的代码。

## 格式

- **包**：`pnpm pack` 产出的标准 npm `.tgz`，遵循 dsh 官方插件协议（Charter ADR 0001）。文件名 `<scope>-<name>-<version>.tgz`（去掉 `@`，`/` 换成 `-`）。
- **包签名** `<file>.tgz.sig`：一行标准 base64，内容是对 `.tgz` 的 32 字节 sha256 摘要做的 64 字节 Ed25519 签名（`ed25519.Sign(priv, sha256(tgz))`），首尾空白忽略。与 Alcove `internal/plugins/sig` 一致。不带 key id，校验方逐个试受信公钥。
- **公钥**：一行标准 base64 的 32 字节（容忍前缀 `ed25519:`）；索引里的 `keyId` = sha256(公钥原始字节) 前 8 字节的十六进制。
- **索引** `index.json`：见 [`schema/index.schema.json`](schema/index.schema.json)。签名覆盖 `{schemaVersion, plugins, signedAt}` 的规范 JSON（键排序、无空白、不转义 HTML 字符；文档里只有字符串、整数、布尔、数组、对象，等同 RFC 8785），前缀 `"dovetail-index-v1\n"`。验证方按读到的 `plugins` 原样计算，不按自己认识的字段重建，这样以后新增字段不会让签名失效。`schemaVersion` 2 增加了 `versions[].description`；只认 1 的旧客户端会直接拒绝 2，而不是报签名错误。包的 `url`/`sigUrl` 相对 `index.json`，所以整个目录可以原样搬到任何静态站或内网镜像。
- **宿主校验顺序**：索引签名 → 下载 `.tgz` 与 `.sig` → sha256 与 size 等于索引条目 → `.sig` 覆盖同一 sha256 且由受信公钥签 → 读包内 `package.json`，名称版本与条目一致 → 按 Alcove SPEC 3.2 继续安装。
- **安装前先把 `.tgz` 放到宿主自己的持久包仓**再 `dsh plugin add`：dsh profile 记录的是 `.tgz` 的绝对路径，文件挪走后该 profile 后续的安装都会失败（Charter validation-report 第 3、4 节实测）。不带 `dsh.bundle` 的包 `dsh plugin add` 不会回滚，只会被当作普通依赖装上，所以 `dsh.bundle.patch` 是硬性检查。第一方公钥内置；组织公钥由 Cloister 策略下发。

## 包规则（`pack`、`sign`、`publish`、`verify` 都会检查）

- `name` 合法、`version` 是 SemVer；不得有 `preinstall`/`install`/`postinstall`/`prepare` 脚本，不得有 `binding.gyp`。
- `dependencies`、`optionalDependencies`、`peerDependencies` 都只能是 registry 版本范围（不能 `file:`、`link:`、git、URL），否则镜像无法解析；可选与 peer 依赖默认也会安装。
- dsh 包（声明了 `dsh` 字段的包，以及既无 `alcove` 也无 `gatehouse` 字段的包）：必须有 `engines.dsh` 与 `dsh.bundle.patch`，patch 文件在包内。Alcove 插件只有带 dsh bundle 时才声明 `dsh`（ADR 0009 决定 4）。
- `alcove` 字段：`protocol: 1`、`host` 非空、`sidecar` 路径是包内相对路径（不含 `..`、不是绝对路径）且文件在包内。`gatehouse` 字段：`protocol: 1`、`host` 非空、`executable` 列出的文件在包内。

## CLI

```
go build -o dovetail ./registry/cli
dovetail keygen first-party                       # first-party.key（保密）+ first-party.pub
dovetail pack plugins/alcove/daily -o out         # 检查 → pnpm pack → 再检查 tarball
dovetail sign out/*.tgz -key first-party.key      # 写 .tgz.sig
dovetail publish out/*.tgz -dir site -key first-party.key   # 拷到 site/packages/，更新并重签 site/index.json
dovetail verify https://example.com/plugins/ -pub first-party.pub [-pub org.pub] [-dsh dsh]
dovetail mirror https://example.com/plugins/ /srv/mirror -pub first-party.pub
```

- 同一版本重复发布只允许字节完全相同。
- 同一包的版本只能递增：不得发布低于已发版本的新版本（`Index.Add`/`dovetail publish` 拒绝）。CI 另查 `plugins/alcove/*/package.json` 的版本不低于 `origin/main` 上的版本，Dovetail 随 Alcove 预装时也不会倒退。
- `mirror` 原样保留第一方签名的索引；组织往镜像里 `publish` 自己签的定制包时，索引改由组织密钥签，宿主需同时信任两把公钥。
- `verify -dsh` 会在临时 `DSH_HOME` 里建 profile、`dsh plugin --profile … add <tgz>`、`--dump-config`。dsh 命令行的确切形式待验证周第 2 项核实，本环境未实跑。

## Alcove 正式 CLI 市场

私有仓库的 `Publish CLI plugins to Alcove market` 在每小时第 17 和 47 分钟检查 `yiyiSmallti/precinct-cli` 最新的正式 `v*` Release（`main` 上的 `v<版本>` 标签由 CI 发布；预发布和草稿不上架），也支持根据 `v<版本>` 手动运行。它验证该标签上公开构建工作流的来源证明、六个包的 SHA-256 及包名和版本，然后只为尚未发布的版本签名。同版本同内容跳过，同版本内容不同则整批停止，发布时需要提升对应插件版本。

工作流运行在注册到私有仓库的 `alcove-market` Linux runner 上，`alcove-market-production` 环境仅允许本仓库的 `main` 使用。环境持有原第一方签名密钥 `ALCOVE_MARKET_SIGNING_KEY` 和仅能写入 `alcove-releases` 的 `ALCOVE_MARKET_DEPLOY_KEY`。工作流校验新旧索引和包签名，经一次普通 Git push 更新 `alcove-releases:plugin-market`，并检查签名索引已上线。该分支的部署工作流只部署静态市场文件：先发 GitHub Pages（给还存着旧地址的客户端），再发 Cloudflare 的 Worker `alcove-market`，正式索引地址是 `https://market.precinct.cloud/plugins/index.json`，上线检查也看这个地址。若要恢复前一版索引，可在发布分支 revert 对应市场提交，让 Pages 重新部署。

## Alcove 插件上架

`Publish pstack to Alcove market` 与 CLI 市场同一套做法，来源换成 `yiyiSmallti/precinct-pstack`：每小时第 7 和 37 分钟检查它最新的正式 `v*` Release（也可按 `v<版本>` 手动运行），验证 `release.yml` 的来源证明、唯一一个 `precinct-pstack-<版本>.tgz` 的 SHA-256、包名与版本和 tag 一致，再只为索引里还没有的版本签名上架。同版本同内容跳过，同版本内容不同则停止。三条市场工作流共用一个并发组，不会同时推送索引。

`Publish Alcove plugins to Alcove market` 在 main 的插件 package.json 变更时自动运行，也可手动运行。在 macOS runner 上编译通用版桌面助手，随后在 Linux runner 上用 `build.sh` 构建、`dovetail pack` 打包 `@precinct/daily`、`@precinct/cloister`、`@precinct/browser` 与 `@precinct/computer-use`，产物带 `SHA256SUMS` 传给 `alcove-market` runner；那里校验校验和与包名版本，只签名并发布正式索引里还没有的版本，后续推送与上线检查同 CLI 市场。构建不是逐字节可复现的，已上架的版本原样保留，要发布新内容必须提升版本号。`daily` 用到的宿主能力（如 `task_source`）要 Alcove 0.1.7 起才认，`alcove.host` 相应写为 `>=0.1.7`。

## 端到端

`e2e/d1-cli.sh`：打包五个包（四个插件骨架 + `daily-tools`）→ 签名 → 发布 → 经 HTTP 校验 → 不受信公钥被拒 → 镜像 → 组织追加定制包 → 篡改包被拒 → 篡改索引被拒。Alcove 里 `dovetail` 插件浏览与安装的部分等 Alcove 插件宿主就绪后补进来。
