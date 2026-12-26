# 协议支付（PayCore）

在 **支付管理 → 协议支付** 中选择 **通道配置**。这是与 GoPay、MoMo、PayPal、直卡协议并列的独立选项。只有这个选项需要 PayCore，其他通道沿用原来的配置。

## 服务边界

SunnyRegister 的 React 页面经 Go 后端访问独立的 [PayCore OpenAPI v1](https://github.com/awesdfr/gpt-automation/tree/main/paycore)。接入方式沿用参考项目的 `outlook-register/webui/paycore.py`，使用 `paycore/app/api_v1.py` 的服务间接口。提交后的支付处理器、任务队列、账户池、出口池、卡库和卡台仍由 PayCore 运行。SunnyRegister 的安装包和 Compose 文件不会安装或启动 PayCore，也无需把对方的 WebUI 或 Python 依赖装到 SunnyRegister 的 Worker 中。

启用前需要可访问的 PayCore 服务、该服务 `api_v1_keys` 中的一把密钥、可用的支付账户和支付卡来源。原项目公开包的 `paycore/app/cardplatform.py` 只提供卡台接口，未接入发卡服务时余额检查会返回 `CARD_PLATFORM_NOT_CONFIGURED`。可指定 PayCore 卡库已有的卡 ID，留空时按 PayCore 服务设置分配。开卡、销卡和交易结果取决于实际接入的支付服务。

## 连接配置

1. 在通道配置中填写服务地址和 API Key，选择默认订阅套餐、账单国家及是否在确认后立即执行，保存配置。
2. 查看连接检测。`ping` 成功后才会读取 `plans` 和 `balance`。卡台不可用时仍可查看套餐和询价。点击 **测试连接** 不会创建订单。
3. 如需使用本地账户、手填会话或远程服务，先在 Go 服务环境中设置 `PAYCORE_BASE_URL`，重启 Go 服务。地址和密钥的环境配置只传给 Go 服务。

| 配置项 | 作用 |
| --- | --- |
| `PAYCORE_BASE_URL` | 固定受信任的服务地址，以 `/v1` 结尾。默认值为 `http://127.0.0.1:8787/v1`。未显式固定时，页面只能设置 `localhost`、`127.0.0.1`、`[::1]` 或 `host.docker.internal` 的 `/v1` 地址，只能使用 PayCore 账户池。 |
| `PAYCORE_API_KEY_FILE` | Go 进程可读的密钥文件路径，容器部署填写容器内路径。优先读取文件。 |
| `PAYCORE_API_KEY` | 可选环境密钥。未指定文件或文件不可读时读取。环境密钥或密钥文件启用时，页面不可更换或清除密钥。未显式指定地址时使用默认本机地址。 |
| `PAYCORE_CONFIG_FILE` | 页面设置文件，默认在 Go 进程工作目录下的 `data/paycore.json`，Docker 中为 `/app/data/paycore.json`。 |

页面提交的密钥不会在接口中返回。未使用服务端密钥时，Go 将密钥明文写入上述配置文件，使用原子替换写入，在支持 Unix 权限的系统中新文件权限为 `0600`。备份该目录时应按密钥管理。清空输入框并保存会保留现有密钥，要删除请勾选 **保存时清除已有密钥**。更换服务地址时需要重新填写或明确清除旧密钥。Go 禁止跟随服务重定向，跨主机部署建议使用 HTTPS。

### 原生或 Docker 部署

原生部署可在项目 `.env` 中设置同机服务地址，重启后在页面填写密钥。

```dotenv
PAYCORE_BASE_URL=http://127.0.0.1:8787/v1
```

在容器里，`127.0.0.1` 指向 Go 容器本身。本地 `docker-compose.yml` 已设置 `host.docker.internal`，宿主机上的 PayCore 必须能从容器网络访问。仅监听宿主机回环地址的服务在部分网络环境中不能直接访问。也可以使用共享容器网络中可解析的服务名。

```dotenv
PAYCORE_BASE_URL=http://host.docker.internal:8787/v1
```

`.env` 改动后重建 Go 容器，使配置生效。

```bash
docker compose up -d --build --no-deps sunnyregister
```

生产环境可把现有密钥文件保存到 `./secrets/paycore_api_key`，通过额外的 `compose.paycore.yml` 只挂载给 Go 服务。未启用该通道时无需创建这个文件。

```yaml
services:
  sunnyregister:
    environment:
      PAYCORE_API_KEY_FILE: /run/secrets/paycore_api_key
    secrets:
      - paycore_api_key
secrets:
  paycore_api_key:
    file: ./secrets/paycore_api_key
```

```bash
docker compose -f docker-compose.production.yml -f compose.paycore.yml config --quiet
docker compose -f docker-compose.production.yml -f compose.paycore.yml up -d --build --no-deps sunnyregister
```

生产部署需在 `.env` 中另行指定 Go 容器可访问的 `PAYCORE_BASE_URL`。后续更新也使用上面的两个 Compose 文件。

## 询价与提交

| 支付业务 | 可调整参数 |
| --- | --- |
| 个人订阅 `subscribe` | Plus、Go、Pro 5×、Pro 20×、Pro Max 和账单国家 |
| 团队版 `business` | 标准席位和高级席位，总数 2–200，至少 1 个标准席位 |
| Codex 额度 `codex_credit` | 250–250000，每次增加 250 |
| 套餐升级 `upgrade_pro5`、`upgrade_pro20`、`upgrade_promax` | 目标套餐和账单国家 |

1. 选择业务、账单国家、账户和可选的卡库 ID、账单姓名、PayCore 出口。可用业务以通道返回的目录为准，实际支持的套餐和国家组合由询价确认。更换国家会清空之前选定的出口。
2. 点击 **查询价格**。金额按通道的最小货币单位转换。`pending=true` 表示金额待定，不能视作零元。报价和授权额度只是预估，实际扣费看支付方的结账记录。
3. 点击 **核对订单**，核实账户、业务、金额、卡及执行方式。勾选 **确认后自动执行** 时，确认后由 PayCore 调度支付。取消勾选时只创建任务，需到 PayCore 控制台启动。建单过程本身可能分配卡资源。
4. 提交前会重新获取报价。报价变化时需重新询价确认。相同请求号只建单一次，同一通道同一邮箱有未结束订单时会阻止再次提交。

PayCore 账户池支持按套餐筛选，再按邮箱或编号搜索最多 500 个结果。使用本地账户时按邮箱搜索并读取所选会话，单次最多列出 300 项。手填 Session 支持 JSON 对象和序列化一次的 JSON 字符串。后两种来源均要求显式固定服务地址，确认后才会把所选账户的 `accessToken`、邮箱及可用的用户和账户标识发给该服务。请只配置由自己管理或信任的接收方。PayCore 自身会保存任务数据。

SunnyRegister 不在订单表、审计请求体或浏览器存储中写入会话令牌、卡号和 CVV。浏览器只记住支付方式与子页。支付记录保存到 PostgreSQL 的 `sunny_paycore_orders`，包含账户邮箱、业务、报价、通道、任务号、状态以及服务返回的脱敏卡尾号、出口 IP 和错误码。记录只覆盖从本页提交的任务。

## 状态与核对

- 后端每 12 秒检查一次当前通道的未结束订单，每轮最多 100 笔、并发 4、超时 30 秒。也可点 **同步** 或 **同步活动订单**。切换到其他服务地址后，原通道订单仍可查看，恢复原地址后才能继续同步。
- **取消** 后会再查询 PayCore，以查询结果为准。已完成的支付不会因此退款。`manual_review` 需在 PayCore 复核，仍会参与同步。
- 断连或收到无法识别的建单回执时，系统保留 **待核对** 记录，不自动重新提交。服务重启后超过两分钟仍在提交中的订单也会转为待核对。
- 先在 PayCore 控制台比对邮箱、业务和创建时间。已建单时点 **核对** 填写 `TASK-YYYYMMDD-XXXXXXXXXXXX` 格式的任务号，系统会查询并验证任务号和业务。只有确认未建单且未扣款时才能勾选 **已核对，PayCore 未建单且未扣款** 关闭记录。

## 对接范围

使用的 `/v1` 接口包括 `ping`、`plans`、`accounts`、`proxies`、`balance`、`price`、`orders`、`orders/{task_id}` 和 `orders/{task_id}/cancel`。请求由 Go 添加 `X-API-Key`。仅使用 PayCore 已有的出口 ID 或服务默认分配，不在表单中收集代理密码。

Codex 额度和 OpenAI 平台 API 余额属于不同业务。参考项目的 `/v1/openai/credit` 依赖 `tools/openai_credit_cli.py`，所提供源码包没有这个文件。此次接入不包含平台余额充值并建 Key、密码和 2FA 转交、自动退款执行器或底层反检测逻辑。

## 验证参考源码兼容性

可选测试 `TestPayCoreReferenceCatalog` 使用 Python 读取指定源码目录的业务规则，逐项比对套餐、账单国家和建单参数。它不启动任务调度器、不访问外部支付服务、不需要账户或卡。只对可信的本地源码目录运行。在项目根目录执行以下 PowerShell 命令，路径对应解压后包含 `app/domains.py` 的 `paycore` 目录。

```powershell
$env:PAYCORE_REFERENCE_DIR = 'D:\openai_auto_register\gpt-automation-main\paycore'
go -C backend test -count=1 -run '^TestPayCoreReferenceCatalog$' -v .
```
