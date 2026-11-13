# alcove/dovetail

插件市场（Dovetail SPEC 第 5 节）。边车读一份签名索引（网址，或者本机镜像文件夹用于离线导入），在插件详情页列出可安装、可更新的插件；用户点安装后边车下载 `.tgz` 与 `.sig`、核对索引里的摘要与大小和签名，再经宿主的 `plugins.install` 交给 Alcove。Alcove 用自己的受信公钥再校验一遍，并由用户在宿主界面确认每次安装或更新。

- 能力：`settings_page`（市场页）、`sidebar_item`（侧栏入口，显示待更新数）、`plugin_install`（`plugins.list`、`plugins.trustedKeys`、`plugins.install`）。
- 索引地址存在插件自己的设置命名空间 `@precinct/dovetail`；构建时可用 `DOVETAIL_DEFAULT_INDEX` 给默认值。
- 随 Alcove 安装包预装；用户卸载后不会被重新装上。
- 构建：`plugins/alcove/dovetail/build.sh` 后 `dovetail pack plugins/alcove/dovetail -o out`，再用第一方私钥 `dovetail sign`。
