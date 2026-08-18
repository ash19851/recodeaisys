# 在飞牛 fnOS 上部署 recordaisys

本目录是一个**预构建部署包**：`recall` 是在开发机上编译好的 linux/x86_64 静态二进制，NAS 上不需要 Go、不需要编译，只需拉一个几 MB 的 alpine 基础镜像。

## 0. 前置条件

- fnOS 已安装并初始化「Docker」应用（首次打开会要求选存储空间）。
- 如果 NAS 拉取 Docker Hub 镜像慢或失败：Docker 应用 → 左侧「镜像仓库」→ 右上「仓库设置」→ 添加一个国内加速源并设为首选，保存后重试。
- 本包只需要拉 `alpine:3` 一个镜像（约 5 MB）。

## 1. 上传部署包到 NAS

方式任选：

- **飞牛文件管理（推荐，无需 SSH）**：在你选定的存储空间下新建目录，例如
  `docker/recordaisys/`（实际路径形如 `/vol1/1000/docker/recordaisys/`），
  把本目录的 `Dockerfile`、`docker-compose.yml`、`recall`、`Caddyfile`（如有）上传进去。
- **SSH**：控制面板开启 SSH 后 `scp -r deploy/fnos/* fnos-ip:/vol1/1000/docker/recordaisys/`。

## 2. 创建 Compose 项目

> 注意：通过飞牛文件管理网页上传的文件会丢失可执行权限位，`Dockerfile` 里的
> `RUN chmod +x` 就是为这种情况准备的，不要用旧版没有这一行的 Dockerfile。

- **界面方式**：Docker 应用 → 「Compose」→「新增项目」→ 项目路径选上面的目录，compose 内容用上传的 `docker-compose.yml` → 创建并启动。
- **SSH 方式**：

  ```bash
  cd /vol1/1000/docker/recordaisys
  docker compose up -d --build
  docker compose logs -f recall    # 看到监听 8080 即正常
  ```

## 3. 初始化管理员与上报 token

容器里没有交互 shell 也能直接执行 recall 子命令：

```bash
cd /vol1/1000/docker/recordaisys
# 创建管理员（把密码换成强密码）
docker compose exec recall recall user add admin --password '换成强密码' --admin --db /data/recall.db
# 给 agent 上报用的 token（明文只显示这一次，记下来）
docker compose exec recall recall token create --user admin --name my-agents --db /data/recall.db
```

浏览器打开 `http://NAS的IP:8080`，用 admin 登录，应能看到 Web UI。

## 4. 各台开发机一键接入（M6 起的推荐流程）

在每台跑 agent 的机器上（不是 NAS，需 Linux/x86_64）执行一条命令：

```bash
curl -sL http://NAS的IP:8080/install.sh | sh -s -- --token rk_第3步生成的token
recall doctor    # 应全为 OK；若提示 ~/.local/bin 不在 PATH，把它加进 PATH 后重新登录
```

这条命令会自动完成（无需手动装二进制、写配置、抄 hook）：

1. 从 NAS 下载 `recall` 二进制到 `~/.local/bin/`；
2. 写 `~/.recall/config.toml`（server 指向该 NAS，token 为参数传入）；
3. 校验 token 有效（无效会报错退出，什么都不改）；
4. 探测本机已装的 agent 并接入：kimi-code hook（SessionEnd）、
   zcode hook（Stop）、opencode 插件（session.idle）。
   修改任何已存在的 agent 配置前自动备份为 `<文件>.bak.<时间戳>`，
   重复执行幂等；`recall uninstall [--purge]` 可精确移除。

公网部署后把命令里的地址换成 `https://你的域名`（Caddy 反代会带上
`X-Forwarded-*` 头，脚本自动推导）。

手动步骤（备选）与各 agent 配置片段的细节见项目 `adapters/README.md`。

验证：在开发机上随便和 agent 聊一轮，然后 `recall search --q 关键词` 或刷新 Web UI。

## 5. 公网访问（可选）

需要在公司/外网访问时：

1. 拥有一个域名，A 记录解析到家里公网 IP（动态 IP 就配 DDNS）。
2. 路由器把 80、443 端口转发到 NAS。
3. 把 `Caddyfile` 里的 `your-domain.com` 换成你的域名，取消 `docker-compose.yml` 里 caddy 服务的注释，并把 recall 的端口映射改成 `127.0.0.1:8080:8080`。
4. 重新 `docker compose up -d`。Caddy 会自动申请并续期 Let's Encrypt 证书。
5. 把各开发机 `~/.recall/config.toml` 的 server 改成 `https://你的域名`。

没有公网 IP 的替代方案：frp / Cloudflare Tunnel 等内网穿透，把隧道出口指到 NAS 的 8080 即可，配置不属于本项目范围。

## 6. 备份与升级

- **备份**：数据只有 `./data/recall.db`（含 WAL 文件）。最稳的方式是 `docker compose stop recall`
  后拷贝整个 `data/` 目录再 `start`；不停机时直接 `cp data/recall.db*` 在 WAL 模式下通常也可读，建议在低峰期操作。
- **volume 属主**：容器以非 root（uid 1000）运行。bind mount 的 `./data` 若属主不对
  （首次启动报 permission denied），在宿主机执行一次 `chown -R 1000:1000 ./data`。
- **升级**：在开发机重新 `go build` 出新的 `recall` 二进制替换本目录的旧文件，然后
  `docker compose up -d --build`。SQLite schema 会自动 migrate。

## 故障排查

- 网页能开、`/dl/recall` 下载报 500（`binary unavailable`）：镜像是用**没有读权限**的二进制
  打出来的（飞牛网页上传可能把权限位弄丢成「只可执行」；进程启动只需 `+x`，但下载需要读权限）。
  修复：确认 NAS 上 `ls -l recall` 至少带 `r`（不对就 `chmod 644 recall`），然后
  `docker compose build --no-cache && docker compose up -d --force-recreate`。
  新版 Dockerfile 已用 `RUN chmod 0755` 强制权限，重新上传部署包后不会再踩。
- 启动报 `exec: "recall": executable file not found in $PATH`：先确认 NAS 上的二进制完整——
  `ls -l recall` 与 `md5sum recall` 的结果应和开发机上刚编译出的文件一致（每次构建都会变，
  以开发机为准）；不一致就重新上传。然后**强制重建镜像**（界面上的"重启/重建"可能不会触发 build）：
  `docker compose build --no-cache && docker compose up -d`。
- 页面打不开：`docker compose logs recall`；确认 fnOS 防火墙/安全组放行 8080。
- agent 上报 401：token 错了或用了别的用户的 token；token 只认创建时显示的明文。
- 搜不到中文短词：FTS trigram 索引，少于 3 个字符的词不命中，属于已知限制。
