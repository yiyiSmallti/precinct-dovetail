# D1 市场 CLI

结果：**通过** · 运行于 2026-11-14 06:06:39 UTC · dovetail 13239e6

PRD D1 的 CLI 部分：真实地打包签名五个第一方包，发布到静态目录，经本地 HTTP 校验，镜像到组织目录并由组织密钥续签，再篡改包与索引确认校验会拒。dovetail 插件在 Alcove 里浏览、安装、更新的部分见 precinct-alcove 的 `e2e/market_test.go`。

| 步骤 | 结果 | 细节 |
| --- | --- | --- |
| 生成第一方与组织两把密钥 | ✅ |  |
| pack：检查 package.json、pnpm pack、检查 tarball | ✅ | 五个第一方包：daily-tools、dovetail、daily、cloister、gatehouse-cloister |
| pack 拒绝带 prepare 脚本的包 | ✅ |  |
| 签名格式：.sig 是一行 base64（64 字节 Ed25519 签名，签 .tgz 的 32 字节 sha256 摘要），与 Alcove internal/plugins/sig 一致 | ✅ | 64 字节签名 + 32 字节公钥；cryptography not installed; length check only |
| pack 拒绝 git/本地路径依赖 | ✅ |  |
| keygen 不覆盖已有密钥文件 | ✅ |  |
| sign + publish 到静态目录 | ✅ | index.json 列出 5 个插件，由第一方密钥签名 |
| 同一版本不同内容不得重复发布 | ✅ |  |
| 不同包名展平成同一文件名时拒绝发布 | ✅ |  |
| 经 HTTP 校验索引与全部包 | ✅ | 索引与五个包经 HTTP 全部校验通过 |
| 不信任的公钥：校验被拒 | ✅ |  |
| mirror 到组织内网目录并校验 | ✅ |  |
| 组织在镜像里追加自己签名的定制包，索引改由组织密钥签 | ✅ |  |
| 篡改一个包的字节：校验被拒 | ✅ | verify 指出 FAIL @precinct/cloister，单独校验那个 .tgz 也被拒 |
| 篡改索引：签名校验被拒 | ✅ | 改一个 size 字段后签名校验不过 |
