#!/usr/bin/env bash
set -u

REPO_OWNER="yamatu"
REPO_NAME="yabx"

INSTALL_DIR="/usr/local/V2bX"
CONFIG_DIR="/etc/V2bX"
CONFIG_FILE="${CONFIG_DIR}/config.json"
SERVICE_NAME="V2bX"
BIN_PATH="${INSTALL_DIR}/V2bX"
INIT_CONFIG_SCRIPT="${INSTALL_DIR}/initconfig.sh"
ACME_CF_SCRIPT="${INSTALL_DIR}/acme_cf.sh"
# Multi process mode: one process per node, one generated config per node.
NODES_DIR="${CONFIG_DIR}/nodes"
INSTANCE_PREFIX="v2bx@"
INSTANCE_TEMPLATE_FILE="/etc/systemd/system/v2bx@.service"
# URnetwork residential exit proxy companion gateway (Xray nodes).
UR_BIN_PATH="${INSTALL_DIR}/v2bx-ur"
UR_DIR="${CONFIG_DIR}/ur"
UR_SERVICE_NAME="v2bx-ur"
UR_SERVICE_FILE="/etc/systemd/system/v2bx-ur.service"

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[0;33m'
PLAIN='\033[0m'

info() {
  printf "%b[INFO]%b %s\n" "$GREEN" "$PLAIN" "$1"
}

warn() {
  printf "%b[WARN]%b %s\n" "$YELLOW" "$PLAIN" "$1"
}

error() {
  printf "%b[ERROR]%b %s\n" "$RED" "$PLAIN" "$1"
}

require_root() {
  if [[ ${EUID:-0} -ne 0 ]]; then
    error "必须使用 root 用户运行"
    exit 1
  fi
}

has_cmd() {
  command -v "$1" >/dev/null 2>&1
}

resolve_abs_path() {
  local p="$1"
  if has_cmd readlink; then
    readlink -f "$p" 2>/dev/null || echo "$p"
    return
  fi
  echo "$p"
}

is_installed() {
  [[ -x "$BIN_PATH" ]]
}

is_running() {
  if ! has_cmd systemctl; then
    return 1
  fi
  systemctl is-active --quiet "$SERVICE_NAME"
}

is_enabled() {
  if ! has_cmd systemctl; then
    return 1
  fi
  systemctl is-enabled --quiet "$SERVICE_NAME"
}

check_status() {
  if ! is_installed; then
    return 2
  fi
  if is_running; then
    return 0
  fi
  return 1
}

# The installed kernels and their versions, read from the binary itself so
# the menu cannot drift from what the build actually links.
core_version_lines() {
  if ! is_installed; then
    return 0
  fi
  run_core_binary version 2>/dev/null | grep -E '^[a-z][a-z0-9]* v[0-9]' || true
}

show_status_line() {
  if ! is_installed; then
    echo -e "V2bX 状态: ${RED}未安装${PLAIN}"
    return
  fi

  if multi_mode; then
    echo -e "运行模式: ${GREEN}多进程${PLAIN} ($(instance_summary))"
    if is_running || is_enabled; then
      echo -e "提示: ${YELLOW}单进程服务 V2bX 仍处于运行/自启状态，两个模式不要同时开启${PLAIN}"
      echo -e "      执行 v2bx multi rollback 或 systemctl disable --now V2bX"
    fi
  else
    check_status
    case $? in
      0)
        echo -e "V2bX 状态: ${GREEN}运行中${PLAIN}"
        ;;
      1)
        echo -e "V2bX 状态: ${YELLOW}未运行${PLAIN}"
        ;;
      2)
        echo -e "V2bX 状态: ${RED}未安装${PLAIN}"
        return
        ;;
    esac

    if is_enabled; then
      echo -e "开机自启: ${GREEN}已开启${PLAIN}"
    else
      echo -e "开机自启: ${YELLOW}未开启${PLAIN}"
    fi

    if multi_configs_exist; then
      echo -e "提示: 检测到每节点配置文件，可执行 v2bx multi migrate 切换为多进程模式"
    fi
  fi

  local versions="" line
  while IFS= read -r line; do
    [[ -z "$line" ]] && continue
    versions+="${versions:+ / }$line"
  done < <(core_version_lines)
  if [[ -n "$versions" ]]; then
    echo -e "内核版本: ${versions}"
  fi

  if ur_is_running; then
    echo -e "家宽网关: ${GREEN}运行中${PLAIN} (v2bx-ur)"
  elif [[ -x "$UR_BIN_PATH" ]] && [[ -f "$UR_DIR/bindings.json" ]]; then
    echo -e "家宽网关: ${YELLOW}未运行${PLAIN} (执行 v2bx ur start 启动)"
  fi
}

# ---------------------------------------------------------------- multi process
# One process per node. The reason to prefer it over one process with several
# nodes: updateDNSConfig rewrites the DNS file of a node on every reload and the
# config watcher restarts the process when that file changes, so in one process a
# single node restarts every other node. Separate processes also isolate a crash
# and the CPU and memory of one node from the others.

# The instance names of the generated per node configs in NODES_DIR.
instance_names() {
  local dir="$NODES_DIR" file name
  [[ -d "$dir" ]] || return 0
  for file in "$dir"/*.json; do
    [[ -e "$file" ]] || continue
    name="${file##*/}"
    printf '%s\n' "${name%.json}"
  done
}

# Generated per node configs exist, no matter whether they are running.
multi_configs_exist() {
  local name
  name="$(instance_names | head -n 1)"
  [[ -n "$name" ]]
}

instance_active() {
  has_cmd systemctl && systemctl is-active --quiet "${INSTANCE_PREFIX}$1"
}

instance_enabled() {
  has_cmd systemctl && systemctl is-enabled --quiet "${INSTANCE_PREFIX}$1"
}

# The mode the host is actually in: generated configs are not enough, at least
# one instance has to be running or enabled.
multi_mode() {
  if ! has_cmd systemctl; then
    return 1
  fi
  local name
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    if instance_active "$name" || instance_enabled "$name"; then
      return 0
    fi
  done < <(instance_names)
  return 1
}

instance_summary() {
  local total=0 running=0 name
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    total=$((total + 1))
    if instance_active "$name"; then
      running=$((running + 1))
    fi
  done < <(instance_names)
  printf '%s 个实例, %s 运行中' "$total" "$running"
}

show_instances_status() {
  local name state boot
  if ! multi_configs_exist; then
    warn "未找到每节点配置文件 ($NODES_DIR)"
    return 1
  fi
  echo "实例状态:"
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    if instance_active "$name"; then
      state="${GREEN}运行中${PLAIN}"
    else
      state="${YELLOW}已停止${PLAIN}"
    fi
    if instance_enabled "$name"; then
      boot="开机自启"
    else
      boot="未自启"
    fi
    printf "  %-28s %b  (%s)\n" "$name" "$state" "$boot"
  done < <(instance_names)
  echo
  echo "配置目录: $NODES_DIR"
  echo "查看日志: journalctl -u ${INSTANCE_PREFIX}<节点名> -e --no-pager"
}

# Instances that are enabled but whose config file is gone: they can only fail.
warn_stale_instances() {
  local names="" name listed
  if ! has_cmd systemctl; then
    return 0
  fi
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    listed="${name#${INSTANCE_PREFIX}}"
    listed="${listed%.service}"
    if [[ ! -f "$NODES_DIR/${listed}.json" ]]; then
      names+="${names:+ }${listed}"
    fi
  done < <(systemctl list-unit-files "${INSTANCE_PREFIX}*.service" --no-legend 2>/dev/null | awk '{print $1}')
  if [[ -n "$names" ]]; then
    warn "以下实例已启用但配置已不存在: $names"
    warn "可执行: systemctl disable --now ${INSTANCE_PREFIX}<节点名>"
  fi
}

# Runs one action on every instance.
foreach_instance() {
  local action="$1" name failed="0"
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    case "$action" in
      start) systemctl start "${INSTANCE_PREFIX}${name}" ;;
      stop) systemctl stop "${INSTANCE_PREFIX}${name}" ;;
      restart) systemctl restart "${INSTANCE_PREFIX}${name}" ;;
      enable) systemctl enable "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 ;;
      disable) systemctl disable "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 ;;
    esac || {
      error "${INSTANCE_PREFIX}${name} ${action} 失败"
      failed="1"
    }
  done < <(instance_names)
  if [[ "$failed" == "1" ]]; then
    warn "有实例执行 ${action} 失败，请检查上面的日志"
    return 1
  fi
  case "$action" in
    start) info "已启动全部实例" ;;
    stop) info "已停止全部实例" ;;
    restart) info "已重启全部实例" ;;
    enable) info "已设置全部实例开机自启" ;;
    disable) info "已取消全部实例开机自启" ;;
  esac
}

# In multi process mode the single process unit is the wrong target for
# start/stop/restart/status/log/enable/disable, so those actions are applied to
# every instance instead. It must only be called after multi_mode returned 0.
redirect_multi() {
  case "$1" in
    start | stop | restart | enable | disable)
      foreach_instance "$1"
      ;;
    status)
      show_instances_status
      ;;
    log)
      local name
      name="$(pick_instance)" || return 1
      [[ -n "$name" ]] || return 1
      instance_control log "$name"
      ;;
    *)
      error "未知操作: $1"
      return 1
      ;;
  esac
}

# Writes one config per node. The multi node config is never modified, so
# switching back is one systemctl call.
split_node_configs() {
  local force="${1:-}"
  if [[ ! -f "$CONFIG_FILE" ]]; then
    error "未找到配置文件: $CONFIG_FILE"
    return 1
  fi
  info "正在生成每节点配置文件 (每个节点一份 DNS 配置，互不影响)..."
  if ! run_core_binary split -c "$CONFIG_FILE" -o "$NODES_DIR" $force; then
    error "生成失败，配置未做任何改动"
    return 1
  fi
}

start_all_instances() {
  local failed="0" name
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    if systemctl enable --now "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1; then
      info "已启动 ${INSTANCE_PREFIX}${name}"
    else
      error "${INSTANCE_PREFIX}${name} 启动失败，查看: journalctl -u ${INSTANCE_PREFIX}${name} -e --no-pager"
      failed="1"
    fi
  done < <(instance_names)
  sleep 2
  show_instances_status
  if [[ "$failed" == "1" ]]; then
    warn "有实例启动失败，可随时回退: v2bx multi rollback"
  fi
}

migrate_to_multi() {
  if ! ensure_installed; then
    return 1
  fi
  if ! has_cmd systemctl; then
    error "当前系统没有 systemd，无法使用多进程模式"
    return 1
  fi
  if multi_mode; then
    warn "已经处于多进程模式"
    warn "修改了 $CONFIG_FILE 后重新生成请用: v2bx multi reload"
    return 1
  fi
  if [[ ! -f "$INSTANCE_TEMPLATE_FILE" ]]; then
    error "未找到 systemd 模板单元: $INSTANCE_TEMPLATE_FILE"
    error "请先执行 v2bx update 更新安装脚本(会写入 v2bx@.service)"
    return 1
  fi

  local ans force=""
  read -r -p "将 $CONFIG_FILE 拆分为每节点一个进程，是否继续？[y/N]: " ans
  if [[ ! "$ans" =~ ^[Yy]$ ]]; then
    warn "已取消"
    return 0
  fi
  if multi_configs_exist; then
    read -r -p "$NODES_DIR 已存在配置文件，是否覆盖？[y/N]: " ans
    if [[ ! "$ans" =~ ^[Yy]$ ]]; then
      warn "已取消"
      return 0
    fi
    force="--force"
  fi

  if ! split_node_configs "$force"; then
    return 1
  fi
  if ! multi_configs_exist; then
    error "没有生成任何配置文件，已中止"
    return 1
  fi

  info "停止单进程服务 V2bX (配置文件不会被修改)..."
  systemctl stop V2bX >/dev/null 2>&1 || true
  systemctl disable V2bX >/dev/null 2>&1 || true

  start_all_instances
  warn_stale_instances
  info "回退命令: v2bx multi rollback"
}

reapply_split() {
  if ! ensure_installed; then
    return 1
  fi
  if ! split_node_configs "--force"; then
    return 1
  fi
  local name
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    if instance_active "$name" || instance_enabled "$name"; then
      systemctl restart "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 || \
        error "${INSTANCE_PREFIX}${name} 重启失败，查看: journalctl -u ${INSTANCE_PREFIX}${name} -e --no-pager"
    else
      systemctl enable --now "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 || true
    fi
  done < <(instance_names)
  warn_stale_instances
  show_instances_status
}

rollback_to_single() {
  if ! ensure_installed; then
    return 1
  fi
  if ! multi_configs_exist; then
    warn "当前不是多进程模式"
    return 1
  fi
  local ans
  read -r -p "停止所有 v2bx@ 实例并恢复单进程 V2bX？[Y/n]: " ans
  if [[ -n "$ans" && ! "$ans" =~ ^[Yy]$ ]]; then
    warn "已取消"
    return 0
  fi

  local name
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    systemctl disable --now "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 || \
      systemctl stop "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 || true
  done < <(instance_names)

  if systemctl enable --now V2bX >/dev/null 2>&1; then
    sleep 1
    if is_running; then
      info "已恢复单进程模式"
    else
      warn "V2bX 未启动，查看: v2bx log"
    fi
  else
    error "恢复单进程模式失败，请执行: systemctl status V2bX"
  fi
  info "每节点配置保留在 $NODES_DIR (不会被删除)"
}

pick_instance() {
  local names=() name i=1 choice
  while IFS= read -r line; do
    [[ -n "$line" ]] && names+=("$line")
  done < <(instance_names)
  if [[ ${#names[@]} -eq 0 ]]; then
    error "未找到实例，请先执行 v2bx multi migrate" >&2
    return 1
  fi
  if [[ ${#names[@]} -eq 1 ]]; then
    echo "${names[0]}"
    return 0
  fi
  for name in "${names[@]}"; do
    echo "  $i) $name" >&2
    i=$((i + 1))
  done
  read -r -p "请选择实例编号: " choice
  if [[ ! "$choice" =~ ^[0-9]+$ ]] || ((choice < 1 || choice > ${#names[@]})); then
    error "无效的选择" >&2
    return 1
  fi
  echo "${names[$((choice - 1))]}"
}

instance_control() {
  local action="$1" name="${2:-}"
  if [[ -z "$name" ]]; then
    name="$(pick_instance)" || return 1
  fi
  if [[ ! -f "$NODES_DIR/${name}.json" ]]; then
    error "实例配置不存在: $NODES_DIR/${name}.json"
    return 1
  fi
  case "$action" in
    start)
      systemctl start "${INSTANCE_PREFIX}${name}" || { error "启动失败"; return 1; }
      info "${INSTANCE_PREFIX}${name} 已启动"
      ;;
    stop)
      systemctl stop "${INSTANCE_PREFIX}${name}" || { error "停止失败"; return 1; }
      info "${INSTANCE_PREFIX}${name} 已停止"
      ;;
    restart)
      systemctl restart "${INSTANCE_PREFIX}${name}" || { error "重启失败"; return 1; }
      sleep 1
      if instance_active "$name"; then
        info "${INSTANCE_PREFIX}${name} 已重启"
      else
        error "重启后实例未运行，查看: journalctl -u ${INSTANCE_PREFIX}${name} -e --no-pager"
        return 1
      fi
      ;;
    status)
      systemctl status "${INSTANCE_PREFIX}${name}" --no-pager -l
      ;;
    log)
      journalctl -u "${INSTANCE_PREFIX}${name}.service" -e --no-pager -f
      ;;
    enable)
      systemctl enable "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 || { error "设置开机自启失败"; return 1; }
      info "${INSTANCE_PREFIX}${name} 已设置开机自启"
      ;;
    disable)
      systemctl disable "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 || { error "取消开机自启失败"; return 1; }
      info "${INSTANCE_PREFIX}${name} 已取消开机自启"
      ;;
    *)
      error "未知操作: $action"
      return 1
      ;;
  esac
}

instance_menu() {
  local name num
  name="$(pick_instance)" || return 1
  [[ -n "$name" ]] || return 1
  echo "实例: $name"
  echo "1. 启动"
  echo "2. 停止"
  echo "3. 重启"
  echo "4. 状态"
  echo "5. 查看日志 (Ctrl+C 退出)"
  echo "6. 设置/取消开机自启"
  echo "0. 返回"
  read -r -p "请输入选择 [0-6]: " num
  case "$num" in
    1) instance_control start "$name" ;;
    2) instance_control stop "$name" ;;
    3) instance_control restart "$name" ;;
    4) instance_control status "$name" ;;
    5) instance_control log "$name" ;;
    6)
      if instance_enabled "$name"; then
        instance_control disable "$name"
      else
        instance_control enable "$name"
      fi
      ;;
    0) return 0 ;;
    *) warn "请输入 0-6 的数字" ;;
  esac
}

show_multi_menu() {
  local num
  while true; do
    if [[ -t 1 ]] && has_cmd clear; then
      clear
    fi
    cat <<'MENUEOF'
V2bX 多进程模式 (每个节点一个进程)
----------------------------------------
1. 查看各实例状态
2. 切换为多进程模式(拆分配置文件并启动实例)
3. 重新生成配置并重启所有实例(修改 config.json 后使用)
4. 回退到单进程模式
5. 单个实例操作(启动/停止/重启/日志)
6. 查看多进程模式说明
0. 返回主菜单
----------------------------------------
MENUEOF
    if multi_mode; then
      echo -e "当前模式: ${GREEN}多进程${PLAIN} ($(instance_summary))"
    else
      echo -e "当前模式: ${YELLOW}单进程${PLAIN}"
    fi
    read -r -p "请输入选择 [0-6]: " num
    case "$num" in
      1) show_instances_status; pause_back ;;
      2) migrate_to_multi; pause_back ;;
      3) reapply_split; pause_back ;;
      4) rollback_to_single; pause_back ;;
      5) instance_menu; pause_back ;;
      6) show_multi_help; pause_back ;;
      0) return 0 ;;
      *) warn "请输入 0-6 的数字"; pause_back ;;
    esac
  done
}

show_multi_help() {
  cat <<'HELPEOF'
多进程模式说明
1) 每个节点一个进程: v2bx@<节点名>.service
2) 每个进程使用 /etc/V2bX/nodes/<节点名>.json，并拥有自己的
   DNS 配置 (nodes/dns/) 与日志 (nodes/log/)
3) /etc/V2bX/config.json 不会被修改，回退只需恢复 V2bX 服务
4) 切换: v2bx multi migrate / v2bx multi rollback
5) 修改 config.json 后: v2bx multi reload
6) 单个实例日志: journalctl -u v2bx@<节点名> -e --no-pager
7) 节点数远多于机器核心数时不建议使用多进程模式

为什么不建议两个模式同时开启:
两个模式都会把节点监听在相同的端口上，同时运行会导致端口冲突,
所以 migrate 会自动停止并禁用单进程的 V2bX 服务。
HELPEOF
}

pause_back() {
  read -r -p "按回车返回主菜单: " _
}

download_install_script() {
  local url="https://raw.githubusercontent.com/${REPO_OWNER}/${REPO_NAME}/main/install.sh"
  local out="/tmp/v2bx_install.sh"

  if has_cmd wget; then
    wget -N -O "$out" "$url"
    return $?
  fi
  if has_cmd curl; then
    curl -fsSL "$url" -o "$out"
    return $?
  fi

  error "当前系统缺少 wget/curl，无法下载安装脚本"
  return 1
}

run_install_script() {
  local version="${1:-}"
  if ! download_install_script; then
    return 1
  fi
  chmod +x /tmp/v2bx_install.sh
  if [[ -n "$version" ]]; then
    bash /tmp/v2bx_install.sh "$version"
  else
    bash /tmp/v2bx_install.sh
  fi
}

ensure_installed() {
  if ! is_installed; then
    error "未检测到 V2bX，请先安装"
    return 1
  fi
  return 0
}

run_core_binary() {
  local target="$BIN_PATH"
  local self_path
  local target_path

  self_path="$(resolve_abs_path "$0")"
  target_path="$(resolve_abs_path "$target")"

  if [[ "$target_path" == "$self_path" ]]; then
    target="/usr/bin/v2bx-bin"
    target_path="$(resolve_abs_path "$target")"
  fi

  if [[ ! -x "$target" ]]; then
    error "核心二进制不存在: $target"
    return 1
  fi
  if [[ "$target_path" == "$self_path" ]]; then
    error "检测到命令路径冲突，请重新执行安装脚本修复"
    return 1
  fi

  "$target" "$@"
}

start_service() {
  if multi_mode; then
    redirect_multi start
    return $?
  fi
  if ! ensure_installed; then
    return 1
  fi
  if is_running; then
    warn "V2bX 已在运行"
    return 0
  fi
  if ! systemctl start "$SERVICE_NAME"; then
    error "启动失败，请检查日志"
    return 1
  fi
  sleep 1
  if is_running; then
    info "V2bX 启动成功"
  else
    error "V2bX 可能启动失败，请执行 v2bx log 查看日志"
    return 1
  fi
}

stop_service() {
  if multi_mode; then
    redirect_multi stop
    return $?
  fi
  if ! ensure_installed; then
    return 1
  fi
  if systemctl stop "$SERVICE_NAME"; then
    info "V2bX 停止成功"
  else
    error "停止失败"
    return 1
  fi
}

restart_service() {
  if multi_mode; then
    redirect_multi restart
    return $?
  fi
  if ! ensure_installed; then
    return 1
  fi
  if ! systemctl restart "$SERVICE_NAME"; then
    error "重启失败"
    return 1
  fi
  sleep 1
  if is_running; then
    info "V2bX 重启成功"
  else
    error "重启后服务未运行，请执行 v2bx log 查看日志"
    return 1
  fi
}

status_service() {
  if multi_mode; then
    redirect_multi status
    return $?
  fi
  if ! ensure_installed; then
    return 1
  fi
  systemctl status "$SERVICE_NAME" --no-pager -l
}

log_service() {
  if multi_mode; then
    redirect_multi log
    return $?
  fi
  if ! ensure_installed; then
    return 1
  fi
  journalctl -u "${SERVICE_NAME}.service" -e --no-pager -f
}

enable_service() {
  if multi_mode; then
    redirect_multi enable
    return $?
  fi
  if ! ensure_installed; then
    return 1
  fi
  if systemctl enable "$SERVICE_NAME" >/dev/null 2>&1; then
    info "已设置开机自启"
  else
    error "设置开机自启失败"
    return 1
  fi
}

disable_service() {
  if multi_mode; then
    redirect_multi disable
    return $?
  fi
  if ! ensure_installed; then
    return 1
  fi
  if systemctl disable "$SERVICE_NAME" >/dev/null 2>&1; then
    info "已取消开机自启"
  else
    error "取消开机自启失败"
    return 1
  fi
}

pick_editor() {
  if [[ -n "${EDITOR:-}" ]] && has_cmd "$EDITOR"; then
    echo "$EDITOR"
    return
  fi
  for e in vim nvim vi nano; do
    if has_cmd "$e"; then
      echo "$e"
      return
    fi
  done
  echo ""
}

edit_config() {
  if ! ensure_installed; then
    return 1
  fi
  mkdir -p "$CONFIG_DIR"
  if [[ ! -f "$CONFIG_FILE" ]]; then
    if [[ -f "$INSTALL_DIR/config.json" ]]; then
      cp -f "$INSTALL_DIR/config.json" "$CONFIG_FILE"
    else
      error "未找到配置文件模板，请先执行安装"
      return 1
    fi
  fi

  local editor
  editor="$(pick_editor)"
  if [[ -z "$editor" ]]; then
    error "未找到可用编辑器，请安装 nano/vim，或设置 EDITOR 环境变量"
    return 1
  fi

  "$editor" "$CONFIG_FILE"
  if multi_mode; then
    warn "当前是多进程模式，实例读取的是 $NODES_DIR/<节点名>.json"
    read -r -p "是否重新生成每节点配置并重启所有实例？[Y/n]: " ans
    if [[ -z "$ans" || "$ans" =~ ^[Yy]$ ]]; then
      reapply_split
    fi
    return 0
  fi
  read -r -p "配置已保存，是否立即重启 V2bX？[Y/n]: " ans
  if [[ -z "$ans" || "$ans" =~ ^[Yy]$ ]]; then
    restart_service
  fi
}

generate_config() {
  if [[ ! -f "$INIT_CONFIG_SCRIPT" ]]; then
    error "未找到配置向导脚本: $INIT_CONFIG_SCRIPT"
    return 1
  fi
  # shellcheck source=/usr/local/V2bX/initconfig.sh
  source "$INIT_CONFIG_SCRIPT"
  if declare -F generate_config_file >/dev/null 2>&1; then
    generate_config_file
  else
    error "配置向导脚本加载失败"
    return 1
  fi
}

run_acme_manager() {
  local action="${1:-setup}"
  if [[ ! -f "$ACME_CF_SCRIPT" ]]; then
    error "ACME Cloudflare helper not found: $ACME_CF_SCRIPT"
    error "Please run: v2bx update"
    return 1
  fi
  chmod +x "$ACME_CF_SCRIPT" >/dev/null 2>&1 || true
  bash "$ACME_CF_SCRIPT" "$action"
}

show_x25519() {
  if ! ensure_installed; then
    return 1
  fi
  run_core_binary x25519
}

# Ranks the online users of every running process (single or multi process
# mode) by their open connections, with an estimate of their devices.
show_online() {
  if ! ensure_installed; then
    return 1
  fi
  run_core_binary online "$@"
}

show_version() {
  if ! ensure_installed; then
    return 1
  fi
  run_core_binary version
}

show_xhttp_help() {
  cat <<'EOF'
协议示例说明
XHTTP:
1) 面板节点协议请使用 vless，network 设为 xhttp
2) 示例配置: /etc/V2bX/config_xhttp_reality.json
3) xhttp 参数模板: /etc/V2bX/xhttp_template.conf

Naive:
1) 面板节点协议请使用 naive
2) 本地节点 Core 请使用 sing
3) 示例配置: /etc/V2bX/config_naive.json
4) naive 需要 TLS 证书，CertMode 不能为 none

Hysteria2:
1) 面板节点协议请使用 hysteria2
2) 本地节点 Core 请使用 sing
3) 示例配置: /etc/V2bX/config_hysteria2.json
4) hysteria2 需要 TLS 证书，CertMode 不能为 none
5) hysteria2 走 UDP，防火墙需放行节点端口的 UDP

通用:
1) 主配置文件: /etc/V2bX/config.json
提示: 修改完配置后执行 v2bx restart
EOF
}

uninstall_v2bx() {
  read -r -p "确定要卸载 V2bX 吗？[y/N]: " ans
  if [[ ! "$ans" =~ ^[Yy]$ ]]; then
    warn "已取消卸载"
    return 0
  fi

  local name
  while IFS= read -r name; do
    [[ -z "$name" ]] && continue
    systemctl disable --now "${INSTANCE_PREFIX}${name}" >/dev/null 2>&1 || true
  done < <(instance_names)
  systemctl stop "$UR_SERVICE_NAME" >/dev/null 2>&1 || true
  systemctl disable "$UR_SERVICE_NAME" >/dev/null 2>&1 || true
  systemctl stop "$SERVICE_NAME" >/dev/null 2>&1 || true
  systemctl disable "$SERVICE_NAME" >/dev/null 2>&1 || true
  rm -f /etc/systemd/system/V2bX.service "$INSTANCE_TEMPLATE_FILE" "$UR_SERVICE_FILE"
  systemctl reset-failed "${INSTANCE_PREFIX}*" >/dev/null 2>&1 || true
  rm -rf "$CONFIG_DIR"
  rm -rf "$INSTALL_DIR"
  rm -f /usr/bin/v2bx /usr/bin/V2bX /usr/bin/v2bx-bin /usr/bin/v2bx-ur
  systemctl daemon-reload >/dev/null 2>&1 || true
  systemctl reset-failed >/dev/null 2>&1 || true

  info "卸载完成"
}

# ------------------------------------------------------- URnetwork residential

ur_is_installed() {
  [[ -x "$UR_BIN_PATH" ]]
}

ur_is_running() {
  has_cmd systemctl && systemctl is-active --quiet "$UR_SERVICE_NAME"
}

ur_is_enabled() {
  has_cmd systemctl && systemctl is-enabled --quiet "$UR_SERVICE_NAME"
}

ensure_ur_installed() {
  if ! ur_is_installed; then
    error "未检测到家宽伴生网关: $UR_BIN_PATH"
    error "请先执行 v2bx update 重新安装/编译（会一并安装 v2bx-ur）"
    return 1
  fi
  return 0
}

run_ur_binary() {
  if ! ensure_ur_installed; then
    return 1
  fi
  V2BX_UR_DIR="$UR_DIR" "$UR_BIN_PATH" "$@"
}

ensure_ur_service_file() {
  if ! has_cmd systemctl; then
    error "当前系统没有 systemd，无法管理 ${UR_SERVICE_NAME}.service"
    return 1
  fi
  if [[ -f "$UR_SERVICE_FILE" ]]; then
    return 0
  fi
  cat > "$UR_SERVICE_FILE" <<EOF
[Unit]
Description=V2bX URnetwork Residential Exit Gateway
Documentation=https://github.com/${REPO_OWNER}/${REPO_NAME}
After=network-online.target nss-lookup.target
Wants=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=simple
User=root
WorkingDirectory=${INSTALL_DIR}
Environment=V2BX_UR_DIR=${UR_DIR}
ExecStart=${UR_BIN_PATH} serve --dir ${UR_DIR}
ExecReload=/bin/kill -HUP \$MAINPID
Restart=on-failure
RestartSec=5s
LimitNOFILE=51200

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload >/dev/null 2>&1 || true
}

ur_service_control() {
  local action="$1"
  if ! ensure_ur_installed; then
    return 1
  fi
  if ! has_cmd systemctl; then
    error "当前系统没有 systemd"
    return 1
  fi
  case "$action" in
    start)
      ensure_ur_service_file || return 1
      if [[ ! -f "$UR_DIR/client.jwt" ]]; then
        error "未找到 $UR_DIR/client.jwt，请先初始化 URnetwork 账号"
        return 1
      fi
      systemctl start "$UR_SERVICE_NAME" || { error "启动 ${UR_SERVICE_NAME} 失败"; return 1; }
      sleep 1
      if ur_is_running; then
        info "家宽网关 ${UR_SERVICE_NAME} 已启动"
      else
        error "家宽网关启动后未运行，查看: v2bx ur log"
        return 1
      fi
      ;;
    stop)
      systemctl stop "$UR_SERVICE_NAME" || { error "停止 ${UR_SERVICE_NAME} 失败"; return 1; }
      info "家宽网关 ${UR_SERVICE_NAME} 已停止"
      ;;
    restart)
      ensure_ur_service_file || return 1
      systemctl restart "$UR_SERVICE_NAME" || { error "重启 ${UR_SERVICE_NAME} 失败"; return 1; }
      sleep 1
      if ur_is_running; then
        info "家宽网关 ${UR_SERVICE_NAME} 已重启"
      else
        error "家宽网关重启后未运行，查看: v2bx ur log"
        return 1
      fi
      ;;
    status)
      systemctl status "$UR_SERVICE_NAME" --no-pager -l
      ;;
    log)
      journalctl -u "${UR_SERVICE_NAME}.service" -e --no-pager -f
      ;;
    enable)
      ensure_ur_service_file || return 1
      systemctl enable "$UR_SERVICE_NAME" >/dev/null 2>&1 || { error "设置开机自启失败"; return 1; }
      info "已设置 ${UR_SERVICE_NAME} 开机自启"
      ;;
    disable)
      systemctl disable "$UR_SERVICE_NAME" >/dev/null 2>&1 || { error "取消开机自启失败"; return 1; }
      info "已取消 ${UR_SERVICE_NAME} 开机自启"
      ;;
    *)
      error "未知操作: $action"
      return 1
      ;;
  esac
}

ur_apply_v2bx_reload() {
  local ans
  if multi_mode; then
    read -r -p "配置已写入 ${UR_DIR}/bindings.json，是否立即重启所有多进程实例使其生效？[Y/n]: " ans
    if [[ -z "$ans" || "$ans" =~ ^[Yy]$ ]]; then
      foreach_instance restart
    fi
    return 0
  fi
  if is_running; then
    read -r -p "配置已写入 ${UR_DIR}/bindings.json，是否立即重启 V2bX 使其生效？[Y/n]: " ans
    if [[ -z "$ans" || "$ans" =~ ^[Yy]$ ]]; then
      restart_service
    else
      info "若开启了配置热重载，V2bX 会在几秒内自动应用新绑定"
    fi
  fi
}

ur_init_interactive() {
  if ! ensure_ur_installed; then
    return 1
  fi
  mkdir -p "$UR_DIR"
  chmod 700 "$UR_DIR" 2>/dev/null || true
  echo "URnetwork 账号初始化（创建非托管客户端，不占用免费版 1 条 hosted proxy 槽位）"
  echo "1. 使用 API Key (在 https://ur.io/app/account/settings 获取)"
  echo "2. 使用一次性 Auth Code"
  echo "0. 返回"
  local choice key code force_flag="" ans
  read -r -p "请选择 [0-2]: " choice
  if [[ -f "$UR_DIR/client.jwt" && ( "$choice" == "1" || "$choice" == "2" ) ]]; then
    read -r -p "检测到已有 client.jwt，是否强制重新生成？[y/N]: " ans
    [[ "$ans" =~ ^[Yy]$ ]] && force_flag="--force"
  fi
  case "$choice" in
    1)
      read -r -s -p "请输入 URnetwork API Key (输入不回显): " key
      echo
      if [[ -z "$key" ]]; then
        warn "未输入 API Key"
        return 1
      fi
      run_ur_binary init --dir "$UR_DIR" --api-key "$key" $force_flag
      ;;
    2)
      read -r -p "请输入一次性 Auth Code: " code
      if [[ -z "$code" ]]; then
        warn "未输入 Auth Code"
        return 1
      fi
      run_ur_binary init --dir "$UR_DIR" --auth-code "$code" $force_flag
      ;;
    0) return 0 ;;
    *) warn "请输入 0-2"; return 1 ;;
  esac
}

ur_probe_interactive() {
  if ! ensure_ur_installed; then
    return 1
  fi
  if [[ ! -f "$UR_DIR/client.jwt" ]]; then
    warn "尚未初始化 URnetwork 账号，请先执行初始化"
    return 1
  fi
  local countries batch timeout ans
  read -r -p "请输入要探测的国家代码(ISO-2, 逗号分隔) [默认 US,HK,SG,JP,KR,GB,DE,FR,NL,CA,TR]: " countries
  [[ -z "$countries" ]] && countries="US,HK,SG,JP,KR,GB,DE,FR,NL,CA,TR"
  read -r -p "每批并发探测数 [默认 25]: " batch
  [[ -z "$batch" ]] && batch="25"
  read -r -p "单节点超时时间 [默认 14s]: " timeout
  [[ -z "$timeout" ]] && timeout="14s"

  info "开始枚举并探测出口（自动结合 IPPure + ip-api 诚实区分真家宽/运营商/机房）..."
  if ! run_ur_binary probe --dir "$UR_DIR" --countries "$countries" --batch "$batch" --timeout "$timeout"; then
    error "探测失败"
    return 1
  fi

  if ! ur_is_running; then
    read -r -p "是否立即启动家宽网关 (v2bx-ur) 并设为开机自启？[Y/n]: " ans
    if [[ -z "$ans" || "$ans" =~ ^[Yy]$ ]]; then
      ur_service_control enable || true
      ur_service_control start || true
    fi
  fi

  if ur_is_running; then
    read -r -p "是否立即使用 V2bX 内置 Xray 内核验收全部出口连通性？[Y/n]: " ans
    if [[ -z "$ans" || "$ans" =~ ^[Yy]$ ]]; then
      run_core_binary ur test -c "$CONFIG_FILE" --ur-dir "$UR_DIR"
    fi
  fi
}

ur_test_interactive() {
  if ! ensure_installed; then
    return 1
  fi
  if ! ur_is_running; then
    warn "家宽网关 v2bx-ur 当前未运行，正在尝试启动..."
    ur_service_control start || return 1
  fi
  echo "使用 V2bX 内置 Xray 内核测试出口（不依赖外部 sing-box）："
  echo "1. 测试全部出口（保留全部记录）"
  echo "2. 测试全部出口并自动清理失效出口 (--prune)"
  echo "3. 仅测试真家宽出口 (--kind res)"
  echo "4. 测试指定单个出口 ID 或优选池 (如 us-1 / auto-res)"
  echo "0. 返回"
  local num lid
  read -r -p "请选择 [0-4]: " num
  case "$num" in
    1) run_core_binary ur test -c "$CONFIG_FILE" --ur-dir "$UR_DIR" ;;
    2) run_core_binary ur test -c "$CONFIG_FILE" --ur-dir "$UR_DIR" --prune ;;
    3) run_core_binary ur test -c "$CONFIG_FILE" --ur-dir "$UR_DIR" --kind res ;;
    4)
      read -r -p "请输入出口 ID (如 us-1 / auto-res / auto-res-us): " lid
      [[ -z "$lid" ]] && { warn "未输入出口 ID"; return 1; }
      run_core_binary ur test -c "$CONFIG_FILE" --ur-dir "$UR_DIR" --line "$lid"
      ;;
    0) return 0 ;;
    *) warn "请输入 0-4" ;;
  esac
}

ur_pick_xray_node() {
  local allow_all="${1:-0}"
  local rows=() tags=() line idx tag proto nid enabled lid mode dcnt desc
  while IFS=$'\t' read -r idx tag proto nid enabled lid mode dcnt desc; do
    [[ -z "$tag" ]] && continue
    rows+=("$idx|$tag|$proto|$nid|$enabled|$lid|$mode|$dcnt|$desc")
    tags+=("$tag")
  done < <(run_core_binary ur nodes -c "$CONFIG_FILE" --ur-dir "$UR_DIR" --plain 2>/dev/null)

  if [[ ${#tags[@]} -eq 0 ]]; then
    error "未在 $CONFIG_FILE 中找到任何 Xray 节点" >&2
    return 1
  fi

  echo "已配置的 Xray 节点列表:" >&2
  local i status_text
  for i in "${!rows[@]}"; do
    IFS='|' read -r idx tag proto nid enabled lid mode dcnt desc <<< "${rows[$i]}"
    if [[ "$enabled" == "1" ]]; then
      if [[ "$mode" == "domains" ]]; then
        status_text="${GREEN}家宽 ${lid} [域名分流:${dcnt}条]${PLAIN} (${desc})"
      else
        status_text="${GREEN}家宽 ${lid} [全局]${PLAIN} (${desc})"
      fi
    else
      status_text="${YELLOW}直连${PLAIN}"
    fi
    printf "  %2d) %-26s [%-11s #%s]  %b\n" "$((i + 1))" "$tag" "$proto" "$nid" "$status_text" >&2
  done
  if [[ "$allow_all" == "1" ]]; then
    echo "   a) 全部 Xray 节点" >&2
  fi
  echo "   0) 返回" >&2

  local choice
  read -r -p "请选择节点编号: " choice
  if [[ "$choice" == "0" || -z "$choice" ]]; then
    return 2
  fi
  if [[ "$allow_all" == "1" && ( "$choice" == "a" || "$choice" == "A" ) ]]; then
    echo "all"
    return 0
  fi
  if [[ ! "$choice" =~ ^[0-9]+$ ]] || ((choice < 1 || choice > ${#tags[@]})); then
    error "无效的节点编号" >&2
    return 1
  fi
  echo "${tags[$((choice - 1))]}"
}

ur_pick_preset_key() {
  echo "内置分流域名预设:" >&2
  run_core_binary ur domains presets --ur-dir "$UR_DIR" >&2
  local pchoice
  read -r -p "请选择预设编号 [1-5，默认 5]: " pchoice
  case "${pchoice:-5}" in
    1) echo "ai" ;;
    2) echo "streaming" ;;
    3) echo "social-finance" ;;
    4) echo "ai+streaming" ;;
    5) echo "all-preset" ;;
    *) warn "无效编号，使用默认 all-preset" >&2; echo "all-preset" ;;
  esac
}

ur_bind_interactive() {
  if ! ensure_installed; then
    return 1
  fi
  local node_tag rc=0
  node_tag="$(ur_pick_xray_node 1)" || rc=$?
  [[ "$rc" -eq 2 ]] && return 0
  [[ "$rc" -ne 0 || -z "$node_tag" ]] && return 1

  echo
  echo "已选节点: ${node_tag}"
  echo "1. 绑定 / 切换家宽出口"
  echo "2. 关闭家宽，恢复 VPS 直连"
  echo "0. 返回"
  local act
  read -r -p "请选择操作 [0-2]: " act
  case "$act" in
    0) return 0 ;;
    2)
      run_core_binary ur unbind -c "$CONFIG_FILE" --ur-dir "$UR_DIR" --node "$node_tag" || return 1
      ur_apply_v2bx_reload
      return 0
      ;;
    1) ;;
    *) warn "请输入 0-2"; return 1 ;;
  esac

  echo
  echo "选择要展示的出口范围:"
  echo "1. 仅真家宽 + 自动故障转移优选池 (推荐)"
  echo "2. 全部出口 (真家宽 + 运营商 + 机房 + 优选池)"
  echo "3. 仅已通过 Xray 内核验收的出口"
  local filt filter_args=()
  read -r -p "请选择 [1-3，默认 1]: " filt
  case "${filt:-1}" in
    1) filter_args=(--kind res --with-pools) ;;
    2) filter_args=(--kind all --with-pools) ;;
    3) filter_args=(--verified-only --with-pools) ;;
    *) filter_args=(--kind res --with-pools) ;;
  esac

  local exit_ids=() line_rows=() idx lid klabel cc fraud lat ver ip name
  while IFS=$'\t' read -r idx lid klabel cc fraud lat ver ip name; do
    [[ -z "$lid" ]] && continue
    exit_ids+=("$lid")
    line_rows+=("$idx|$lid|$klabel|$cc|$fraud|$lat|$ver|$ip|$name")
  done < <(run_core_binary ur lines --ur-dir "$UR_DIR" "${filter_args[@]}" --plain 2>/dev/null)

  if [[ ${#exit_ids[@]} -eq 0 ]]; then
    warn "没有符合条件的出口，请先执行「枚举并探测多国出口」或切换为显示全部出口"
    return 1
  fi

  echo
  printf "  %3s  %-12s %-6s %-4s %-6s %-7s %-11s %-15s %s\n" "#" "ID" "类型" "国家" "欺诈分" "延迟" "验收" "出口IP" "名称"
  local i
  for i in "${!line_rows[@]}"; do
    IFS='|' read -r idx lid klabel cc fraud lat ver ip name <<< "${line_rows[$i]}"
    printf "  %3d  %-12s %-6s %-4s %-6s %-7s %-11s %-15s %s\n" \
      "$((i + 1))" "$lid" "$klabel" "$cc" "$fraud" "$lat" "$ver" "$ip" "$name"
  done
  echo "    0  取消返回"

  local pick selected_line
  read -r -p "请输入要绑定的出口编号: " pick
  if [[ "$pick" == "0" || -z "$pick" ]]; then
    return 0
  fi
  if [[ ! "$pick" =~ ^[0-9]+$ ]] || ((pick < 1 || pick > ${#exit_ids[@]})); then
    error "无效的出口编号"
    return 1
  fi
  selected_line="${exit_ids[$((pick - 1))]}"

  echo
  echo "选择分流模式:"
  echo "1. 全局走家宽 (该节点全部 TCP 流量走所选家宽)"
  echo "2. 按域名分流 (仅命中域名的流量走家宽，其余直连，节省 30GiB/天 额度)"
  local mode_choice bind_mode="all" preset_arg="" domains_arg="" dom_choice
  read -r -p "请选择 [1-2，默认 1]: " mode_choice
  if [[ "$mode_choice" == "2" ]]; then
    bind_mode="domains"
    echo
    echo "配置该节点的分流域名:"
    echo "1. 继承全局默认分流域名 (可随时在菜单 7 统一修改)"
    echo "2. 选择内置域名预设"
    echo "3. 手动输入自定义域名 (逗号分隔，支持 example.com, full:a.b, keyword:foo)"
    echo "4. 内置预设 + 追加自定义域名"
    read -r -p "请选择 [1-4，默认 1]: " dom_choice
    case "${dom_choice:-1}" in
      1) ;;
      2) preset_arg="$(ur_pick_preset_key)" ;;
      3)
        read -r -p "请输入自定义域名(逗号分隔): " domains_arg
        if [[ -z "$domains_arg" ]]; then
          warn "未输入域名，将继承全局默认分流域名"
        fi
        ;;
      4)
        preset_arg="$(ur_pick_preset_key)"
        read -r -p "请输入追加的自定义域名(逗号分隔): " domains_arg
        ;;
      *) ;;
    esac
  fi

  local ans fail_closed="true" block_quic="true" block_udp=""
  read -r -p "开启 fail-closed (家宽不可用时阻断，不回落 VPS IP)？[Y/n]: " ans
  [[ "$ans" =~ ^[Nn]$ ]] && fail_closed="false"
  read -r -p "自动拦截 UDP/443 (QUIC 回退 TCP，推荐)？[Y/n]: " ans
  [[ "$ans" =~ ^[Nn]$ ]] && block_quic="false"
  if [[ "$bind_mode" == "all" ]]; then
    read -r -p "全局模式下拦截其他非 TCP/UDP 流量防止泄漏 VPS IP？[Y/n]: " ans
    if [[ "$ans" =~ ^[Nn]$ ]]; then
      block_udp="false"
    else
      block_udp="true"
    fi
  fi

  local bind_cmd=(ur bind -c "$CONFIG_FILE" --ur-dir "$UR_DIR" --node "$node_tag" --line "$selected_line" --mode "$bind_mode" --fail-closed="$fail_closed" --block-quic="$block_quic")
  [[ -n "$preset_arg" ]] && bind_cmd+=(--preset "$preset_arg")
  [[ -n "$domains_arg" ]] && bind_cmd+=(--domains "$domains_arg")
  [[ -n "$block_udp" ]] && bind_cmd+=(--block-udp="$block_udp")

  run_core_binary "${bind_cmd[@]}" || return 1

  if ur_is_installed && ! ur_is_running; then
    read -r -p "家宽网关 v2bx-ur 尚未启动，是否立即启动并设为开机自启？[Y/n]: " ans
    if [[ -z "$ans" || "$ans" =~ ^[Yy]$ ]]; then
      ur_service_control enable || true
      ur_service_control start || true
    fi
  fi

  ur_apply_v2bx_reload
}

ur_domains_interactive() {
  if ! ensure_installed; then
    return 1
  fi
  echo "自定义分流域名配置:"
  echo "1. 编辑全局默认分流域名"
  echo "2. 编辑指定 Xray 节点的专属分流域名"
  echo "0. 返回"
  local scope_choice node_arg=() rc=0 picked
  read -r -p "请选择 [0-2]: " scope_choice
  case "$scope_choice" in
    0) return 0 ;;
    1) ;;
    2)
      picked="$(ur_pick_xray_node 0)" || rc=$?
      [[ "$rc" -eq 2 ]] && return 0
      [[ "$rc" -ne 0 || -z "$picked" ]] && return 1
      node_arg=(--node "$picked")
      ;;
    *) warn "请输入 0-2"; return 1 ;;
  esac

  echo
  run_core_binary ur domains show --ur-dir "$UR_DIR" "${node_arg[@]}" || return 1
  echo
  echo "请选择操作:"
  echo "1. 套用内置预设 (AI / 流媒体 / 社交支付 / AI+流媒体 / 全部)"
  echo "2. 添加域名 (支持逗号分隔，如 example.com,full:api.foo.com,keyword:bar)"
  echo "3. 删除指定域名"
  echo "4. 完整替换为新的自定义域名列表"
  echo "5. 重置 (单节点恢复继承全局 / 全局恢复内置默认)"
  echo "0. 返回"
  local act input pkey
  read -r -p "请选择 [0-5]: " act
  case "$act" in
    0) return 0 ;;
    1)
      pkey="$(ur_pick_preset_key)"
      run_core_binary ur domains preset --ur-dir "$UR_DIR" "${node_arg[@]}" --preset "$pkey" || return 1
      ;;
    2)
      read -r -p "请输入要添加的域名(逗号分隔): " input
      run_core_binary ur domains add --ur-dir "$UR_DIR" "${node_arg[@]}" --domains "$input" || return 1
      ;;
    3)
      read -r -p "请输入要删除的域名(逗号分隔): " input
      run_core_binary ur domains remove --ur-dir "$UR_DIR" "${node_arg[@]}" --domains "$input" || return 1
      ;;
    4)
      read -r -p "请输入完整的新域名列表(逗号分隔): " input
      run_core_binary ur domains set --ur-dir "$UR_DIR" "${node_arg[@]}" --domains "$input" || return 1
      ;;
    5)
      run_core_binary ur domains reset --ur-dir "$UR_DIR" "${node_arg[@]}" || return 1
      ;;
    *) warn "请输入 0-5"; return 1 ;;
  esac
  ur_apply_v2bx_reload
}

ur_test_node_interactive() {
  if ! ensure_installed; then
    return 1
  fi
  local node_tag rc=0
  node_tag="$(ur_pick_xray_node 0)" || rc=$?
  [[ "$rc" -eq 2 ]] && return 0
  [[ "$rc" -ne 0 || -z "$node_tag" ]] && return 1
  run_core_binary ur test -c "$CONFIG_FILE" --ur-dir "$UR_DIR" --node "$node_tag"
}

ur_service_menu() {
  echo "家宽网关服务管理 (${UR_SERVICE_NAME})"
  echo "1. 启动"
  echo "2. 停止"
  echo "3. 重启"
  echo "4. 状态"
  echo "5. 查看日志 (Ctrl+C 退出)"
  echo "6. 开启 / 取消开机自启"
  echo "0. 返回"
  local num
  read -r -p "请选择 [0-6]: " num
  case "$num" in
    1) ur_service_control start ;;
    2) ur_service_control stop ;;
    3) ur_service_control restart ;;
    4) ur_service_control status ;;
    5) ur_service_control log ;;
    6)
      if ur_is_enabled; then
        ur_service_control disable
      else
        ur_service_control enable
      fi
      ;;
    0) return 0 ;;
    *) warn "请输入 0-6" ;;
  esac
}

show_ur_menu() {
  local num
  while true; do
    if [[ -t 1 ]] && has_cmd clear; then
      clear
    fi
    cat <<'UREOF'
V2bX 家宽出口代理管理 (URnetwork · 仅支持 Xray 节点)
----------------------------------------
1. 查看家宽状态与 Xray 节点绑定总览
2. 初始化 / 更换 URnetwork 账号 (API Key / Auth Code)
3. 枚举并探测多国出口 (双库识别真家宽 / 运营商 / 机房)
4. 查看已探测出口列表
5. 使用 V2bX 内置 Xray 内核测试出口 (204 延迟 + 落地 IP)
6. 为 Xray 节点绑定 / 切换 / 关闭家宽出口 (支持全局或域名分流)
7. 自定义分流域名配置 (全局默认 / 单节点专属)
8. 测试指定已绑定 Xray 节点的实际出口效果
9. 家宽网关服务管理 (启动 / 停止 / 重启 / 日志 / 自启)
0. 返回主菜单
----------------------------------------
UREOF
    if is_installed; then
      run_core_binary ur status -c "$CONFIG_FILE" --ur-dir "$UR_DIR" 2>/dev/null || true
      echo "----------------------------------------"
    fi
    read -r -p "请输入选择 [0-9]: " num
    case "$num" in
      1) run_core_binary ur status -c "$CONFIG_FILE" --ur-dir "$UR_DIR"; pause_back ;;
      2) ur_init_interactive; pause_back ;;
      3) ur_probe_interactive; pause_back ;;
      4) run_core_binary ur lines --ur-dir "$UR_DIR" --with-pools; pause_back ;;
      5) ur_test_interactive; pause_back ;;
      6) ur_bind_interactive; pause_back ;;
      7) ur_domains_interactive; pause_back ;;
      8) ur_test_node_interactive; pause_back ;;
      9) ur_service_menu; pause_back ;;
      0) return 0 ;;
      *) warn "请输入 0-9 的数字"; pause_back ;;
    esac
  done
}

show_usage() {
  cat <<'EOF'
v2bx 命令用法:
  v2bx                 打开管理菜单
  v2bx install [ver]   安装/重装
  v2bx update [ver]    更新
  v2bx uninstall       卸载
  v2bx start|stop|restart|status|log
  v2bx enable|disable
  v2bx online [参数]    在线用户/连接数排行(估算设备数): --uid <UID> 查看单个用户, --top 0 显示全部
  v2bx multi [action]  多进程模式: status|migrate|reload|rollback|menu
                       单个实例: start|stop|restart|log|status [节点名]
  v2bx ur [action]     家宽出口代理管理(URnetwork, 仅 Xray):
                       menu|status|init|probe|lines|nodes|bind|unbind|domains|test
                       网关服务: start|stop|restart|log|enable|disable
  v2bx config          编辑 /etc/V2bX/config.json
  v2bx generate        配置向导生成 config.json
  v2bx acme [action]   Cloudflare DNS cert setup/issue/renew/status/edit
  v2bx x25519          生成 X25519 密钥
  v2bx version         查看版本(含内核)
  v2bx xhttp           显示 xhttp / naive / hysteria2 使用说明
  v2bx naive           显示 naive 使用说明
EOF
}

show_menu() {
  if [[ -t 1 ]] && has_cmd clear; then
    clear
  fi
  cat <<'EOF'
V2bX 管理菜单
----------------------------------------
0. 修改配置文件
1. 安装/重装 V2bX
2. 更新 V2bX
3. 卸载 V2bX
----------------------------------------
4. 启动 V2bX
5. 停止 V2bX
6. 重启 V2bX
7. 查看 V2bX 状态
8. 查看 V2bX 日志
----------------------------------------
9. 设置开机自启
10. 取消开机自启
11. 生成 X25519 密钥
12. 查看 V2bX / 内核版本
13. 配置向导(新建/重建 config.json, 含 xhttp / naive / hysteria2 预设)
14. 协议示例说明(xhttp / naive / hysteria2)
15. Cloudflare DNS ACME certificate
16. 多进程模式(每节点独立进程)
17. 在线用户/连接数排行
18. 家宽出口代理管理(URnetwork / 仅 Xray)
19. 退出
----------------------------------------
EOF
  show_status_line
}

menu_loop() {
  while true; do
    show_menu
    read -r -p "请输入选择 [0-19]: " num
    case "$num" in
      0) edit_config; pause_back ;;
      1) run_install_script; pause_back ;;
      2)
        read -r -p "输入版本号(留空为最新版): " version
        run_install_script "$version"
        pause_back
        ;;
      3) uninstall_v2bx; pause_back ;;
      4) start_service; pause_back ;;
      5) stop_service; pause_back ;;
      6) restart_service; pause_back ;;
      7) status_service; pause_back ;;
      8) log_service; pause_back ;;
      9) enable_service; pause_back ;;
      10) disable_service; pause_back ;;
      11) show_x25519; pause_back ;;
      12) show_version; pause_back ;;
      13) generate_config; pause_back ;;
      14) show_xhttp_help; pause_back ;;
      15) run_acme_manager setup; pause_back ;;
      16) show_multi_menu; pause_back ;;
      17) show_online; pause_back ;;
      18) show_ur_menu; pause_back ;;
      19) exit 0 ;;
      *) warn "请输入 0-19 的数字"; pause_back ;;
    esac
  done
}

main() {
  require_root

  if [[ $# -gt 0 ]]; then
    local rc=0
    case "$1" in
      start) start_service || rc=$? ;;
      stop) stop_service || rc=$? ;;
      restart) restart_service || rc=$? ;;
      status) status_service || rc=$? ;;
      log) log_service || rc=$? ;;
      enable) enable_service || rc=$? ;;
      disable) disable_service || rc=$? ;;
      config) edit_config || rc=$? ;;
      generate) generate_config || rc=$? ;;
      acme|cert) run_acme_manager "${2:-setup}" || rc=$? ;;
      x25519) show_x25519 || rc=$? ;;
      online | users) shift; show_online "$@" || rc=$? ;;
      version) show_version || rc=$? ;;
      xhttp) show_xhttp_help || rc=$? ;;
      naive) show_xhttp_help || rc=$? ;;
      ur | residential)
        shift
        case "${1:-menu}" in
          menu) show_ur_menu || rc=$? ;;
          init | probe)
            local sub="$1"
            shift
            run_ur_binary "$sub" --dir "$UR_DIR" "$@" || rc=$?
            ;;
          start | stop | restart | log | enable | disable)
            ur_service_control "$1" || rc=$?
            ;;
          status | nodes | lines | bind | unbind | domains | test)
            run_core_binary ur -c "$CONFIG_FILE" --ur-dir "$UR_DIR" "$@" || rc=$?
            ;;
          *)
            run_core_binary ur --help || rc=$?
            ;;
        esac
        ;;
      multi|instances)
        case "${2:-status}" in
          status | list) show_instances_status || rc=$? ;;
          migrate | split) migrate_to_multi || rc=$? ;;
          reload | reapply) reapply_split || rc=$? ;;
          rollback | single) rollback_to_single || rc=$? ;;
          start | stop | restart | log | enable | disable)
            instance_control "$2" "${3:-}" || rc=$?
            ;;
          menu) show_multi_menu || rc=$? ;;
          *) show_multi_help ;;
        esac
        ;;
      server) run_core_binary "$@" || rc=$? ;;
      install) run_install_script "${2:-}" || rc=$? ;;
      update) run_install_script "${2:-}" || rc=$? ;;
      uninstall) uninstall_v2bx || rc=$? ;;
      *) show_usage; rc=1 ;;
    esac
    exit "$rc"
  fi

  menu_loop
}

# Only run when executed, so the functions above can be sourced by tests.
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
