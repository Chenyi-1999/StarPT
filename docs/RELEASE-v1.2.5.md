# StarPT v1.2.5

- 站点管理筛选改为「已配置」「待配置」「全部」。待配置汇总已有种子记录或已填写部分凭据的站点。
- 站点昵称下显示配置状态。自动获取 Passkey 的站点填好 Cookie 即可，需手动填写的凭据缺失时使用浅琥珀色提示。

## Docker 升级

下载完整 Linux amd64 Docker 镜像、校验文件和 Compose。分卷附件的合并和校验方法随发行附件提供。升级现有实例时，将 `PTMOVE_DATA_DIR` 指向原数据目录。

```sh
sha256sum -c starpt-v1.2.5-linux-amd64.tar.gz.sha256
docker load -i starpt-v1.2.5-linux-amd64.tar.gz
docker compose -f compose.starpt.yaml up -d
```
