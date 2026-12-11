#!/usr/bin/env bash
# Public, idempotent host-side installer. Do not modify archived user data.
set -Eeuo pipefail
umask 077

REPO='https://github.com/SawaMEN/boosty_downloader.git'
ETC=/etc/boosty-downloader
DATA=/var/lib/boosty-downloader
PROJECT=/opt/boosty-downloader
BIN=/usr/local/boosty-downloader/boosty-downloader
SERVICE=/etc/systemd/system/boosty-downloader.service
MODE=''
ROOT=''
WORK=''
STAGE=''
BACKUP_PROJECT=''
RESTORE_IMAGE=0
RELEASE_ID=''
NEW_ADMIN=0

COLOR=0
if [[ -t 1 && "${TERM:-dumb}" != dumb && -z "${NO_COLOR:-}" ]]; then COLOR=1; fi
say() { printf '%s\n' "$*"; }
heading() {
  if ((COLOR)); then printf '\033[1;36m%s\033[0m\n' "$*"; else say "$*"; fi
}
step() { heading "[$1/7] $2"; }
die() { printf '[ !! ] %s\n' "$*" >&2; exit 1; }
tty_available() { ( : </dev/tty ) 2>/dev/null; }
confirm_tty() { tty_available && [[ "${BD_NONINTERACTIVE:-0}" != 1 ]]; }

cleanup() {
  if [[ -n "$WORK" && -d "$WORK" ]]; then rm -rf -- "$WORK"; fi
  if [[ -n "$STAGE" && -d "$STAGE" ]]; then rm -rf -- "$STAGE"; fi
}
trap cleanup EXIT
usage() {
  cat <<'HELP'
Boosty Downloader — установка из публичного GitHub.
  sudo bash install.sh [--mode native|docker]
  sudo bash install.sh --help

Если install.sh скачан отдельно, исходники будут загружены автоматически.
Для установки без вопросов задайте BD_PUBLIC_HOST, BD_PORT, BD_TLS_MODE
BD_TLS_MODE=http|selfsigned|existing|letsencrypt (http без сертификата)
BD_ACME_WEBROOT=/path — каталог сайта на существующем веб-сервере для HTTP-01
и при необходимости BD_ADMIN_USER, BD_ADMIN_PASSWORD.
BD_BUILD_FROM_SOURCE=1  — собрать native локально (без скачивания релиза)
BD_NATIVE_BINARY + BD_NATIVE_SHA256 — собственный проверяемый бинарник
BD_SOURCE_REF=main       — ветка или тег для скачивания исходников
BD_RELEASE_TAG=dev|vX.Y.Z — выбрать dev или конкретную стабильную версию
BD_VIDEO_ACCEL=none|amd|intel|nvidia — аппаратное ускорение (опционально)
BD_NONINTERACTIVE=1 — не задавать вопросов, требуется BD_PUBLIC_HOST для новой установки.
Без терминала: native, локальный IP — HTTP 8080, иначе HTTPS 8443.
Режим установки сохраняет прежние архивы, ключи и настройки.
HELP
}
while (($#)); do
  case "$1" in
    --help|-h) usage; exit 0 ;;
    --mode)
      (($# >= 2)) || die 'Укажите native или docker после --mode'
      MODE="$2"; shift 2 ;;
    --mode=*) MODE="${1#--mode=}"; shift ;;
    native|docker)
      [[ -z "$MODE" ]] || die 'Режим указан дважды'
      MODE="$1"; shift ;;
    *) die "Неизвестный аргумент: $1 (используйте --help)" ;;
  esac
done
[[ ${EUID:-$(id -u)} -eq 0 ]] || die 'Запустите: sudo bash install.sh'
[[ "$(uname -s)" == Linux ]] || die 'Поддерживается только Linux'
command -v systemctl >/dev/null || die 'Требуется Linux с systemd'
[[ -d /run/systemd/system ]] || die 'Система не запущена с systemd'
command -v flock >/dev/null || die 'Требуется flock (util-linux)'
mkdir -p /run/lock
exec 9>/run/lock/boosty-downloader-maintenance.lock
flock -n 9 || die 'Другой процесс установки или обновления уже выполняется'
for pending in "$ETC/native-update-pending" "$ETC/docker-update-pending" "$ETC/tls/.renew-pending"; do
  if [[ -e "$pending" || -L "$pending" ]]; then
    die 'Обнаружена незавершённая транзакция. Сначала завершите восстановление через bdy-auto-update --check или bdy-cert-renew для TLS.'
  fi
done
heading '────────────────────────────────────────────────────────'
heading 'BOOSTY DOWNLOADER  |  Установка и восстановление'
heading '────────────────────────────────────────────────────────'
step 1 'Проверка системы и зависимостей'
WORK="$(mktemp -d)"
# When invoked via curl | sudo bash, BASH_SOURCE[0] is unset under set -u.
# In that case there is no adjacent checkout; clone public sources below.
SCRIPT_PATH="${BASH_SOURCE[0]:-}"
STREAMED=0
if [[ -n "$SCRIPT_PATH" ]]; then
  ORIGIN="$(cd -- "$(dirname -- "$SCRIPT_PATH")" && pwd)"
else
  STREAMED=1
  ORIGIN="$(pwd -P)"
fi

install_packages() {
  (($#)) || return 0
  if command -v apt-get >/dev/null; then
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y "$@"
  elif command -v dnf >/dev/null; then dnf install -y "$@"
  elif command -v zypper >/dev/null; then zypper --non-interactive install "$@"
  elif command -v pacman >/dev/null; then
    local -a packages=()
    local package
    for package in "$@"; do
      if [[ "$package" == python3 ]]; then package=python; fi
      packages+=("$package")
    done
    pacman -S --noconfirm --needed "${packages[@]}"
  else die "Установите системные пакеты вручную: $*"; fi
}
require_command() {
  local name="$1" package="$2"
  if ! command -v "$name" >/dev/null; then
    say "Установка зависимости: $package"
    install_packages "$package"
  fi
  command -v "$name" >/dev/null || die "Не найдена команда $name"
}
require_command curl curl
require_command openssl openssl
require_command python3 python3
require_command sha256sum coreutils
require_command git git
step 2 'Получение исходников и выбор режима'

# Preserve a stable installation on ordinary reinstall. Explicit dev or
# a source/custom build remains an operator decision.
installed_tag="$(cat "$ETC/installed-release" 2>/dev/null || true)"
if [[ -z "${BD_RELEASE_TAG:-}" && "${BD_BUILD_FROM_SOURCE:-0}" != 1 && -z "${BD_NATIVE_BINARY:-}" &&
      "$installed_tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  BD_RELEASE_TAG="$installed_tag"
fi
selected_tag="${BD_RELEASE_TAG:-dev}"
[[ "$selected_tag" == dev || "$selected_tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || die 'Недопустимый BD_RELEASE_TAG'
if [[ "$selected_tag" != dev ]]; then
  [[ "${BD_BUILD_FROM_SOURCE:-0}" != 1 && -z "${BD_NATIVE_BINARY:-}" &&
      -z "${BD_SOURCE_SHA:-}" && "${BD_SOURCE_REF:-$selected_tag}" == "$selected_tag" ]] ||
    die 'Стабильный тег нельзя сочетать с произвольным исходным коммитом или бинарником'
fi
# Never accidentally install a stale checkout when the installer came via stdin.
if [[ "$selected_tag" == dev ]] && ((STREAMED == 0)) && [[ -f "$ORIGIN/go.mod" && -f "$ORIGIN/deploy/docker/compose.yaml" ]]; then
  ROOT="$ORIGIN"
else
  require_command git git
  ref="${BD_SOURCE_REF:-main}"
  if [[ "$selected_tag" != dev ]]; then ref="$selected_tag"; fi
  [[ "$ref" =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ && "$ref" != *..* ]] ||
    die 'Недопустимый BD_SOURCE_REF'
  say "Загрузка исходников публичного репозитория ($ref)..."
  if [[ -n "${BD_SOURCE_SHA:-}" ]]; then
    [[ "$BD_SOURCE_SHA" =~ ^[a-f0-9]{40}$ ]] || die 'Некорректный BD_SOURCE_SHA'
    git init -q "$WORK/source"
    git -C "$WORK/source" fetch -q --depth 1 "$REPO" "$BD_SOURCE_SHA" ||
      die 'Не удалось скачать заданный коммит'
    git -C "$WORK/source" checkout -q --detach FETCH_HEAD
    [[ "$(git -C "$WORK/source" rev-parse HEAD)" == "$BD_SOURCE_SHA" ]] || die 'Не совпал коммит исходников'
  else
    git clone --depth 1 --single-branch --branch "$ref" "$REPO" "$WORK/source" ||
      die 'Не удалось скачать исходники из GitHub'
  fi
  ROOT="$WORK/source"
fi
[[ -f "$ROOT/go.mod" && -f "$ROOT/deploy/systemd/boosty-downloader.service" ]] ||
  die 'Отсутствуют файлы проекта'

if [[ "$selected_tag" != dev ]]; then
  curl -fLsS --retry 2 --connect-timeout 12 --max-time 70 \
    "https://github.com/SawaMEN/boosty_downloader/releases/download/$selected_tag/SHA256SUMS" -o "$WORK/stable-sums" ||
    die 'Стабильный релиз недоступен; переход на dev запрещён'
  stable_sha="$(awk '$1=="#" && $2=="commit" {print $3}' "$WORK/stable-sums")"
  [[ "$stable_sha" =~ ^[a-f0-9]{40}$ && "$(git -C "$ROOT" rev-parse HEAD)" == "$stable_sha" ]] ||
    die 'Исходники стабильного тега не совпадают с проверенным манифестом'
  RELEASE_ID="$selected_tag"
fi

oldmode="$(cat "$ETC/mode" 2>/dev/null || echo none)"
if [[ -z "$MODE" ]]; then
  if [[ "$oldmode" == native || "$oldmode" == docker ]]; then
    MODE="$oldmode"
    say "Обновление существующего режима: $MODE"
  else
    if confirm_tty; then
      say '  1  Native / systemd (рекомендуется)'
      say '  2  Docker Compose'
      say '  0  Выход'
      while true; do
        read -r -p 'Режим [1]: ' choice </dev/tty || exit 1
        case "${choice:-1}" in 1) MODE=native; break;; 2) MODE=docker; break;; 0) exit 0;; *) say 'Выберите 1, 2 или 0.';; esac
      done
    else
      MODE=native
      say 'Неинтерактивная установка: native.'
    fi
  fi
fi
[[ "$MODE" == native || "$MODE" == docker ]] || die 'Режим: native или docker'

if [[ "$MODE" == docker ]]; then
  if ! command -v docker >/dev/null || ! docker compose version >/dev/null 2>&1; then
    say 'Требуется Docker Engine с Compose v2; проверка системных пакетов...'
    if command -v apt-get >/dev/null; then
      install_packages docker.io docker-compose-v2 ||
        install_packages docker.io docker-compose-plugin ||
        die 'Не удалось установить Docker Engine + Compose v2. Используйте официальный репозиторий Docker.'
    else
      die 'Установите Docker Engine и Docker Compose v2'
    fi
  fi
  require_command git git
  systemctl enable --now docker.service >/dev/null 2>&1 || true
  docker info >/dev/null 2>&1 || die 'Docker daemon недоступен'
  docker compose version >/dev/null || die 'Отсутствует Docker Compose v2'
fi

if [[ "$MODE" == native ]]; then
  require_command zstd zstd
fi
if ! id boosty-downloader >/dev/null 2>&1; then
  require_command useradd passwd
  useradd --system --home-dir "$DATA" --shell "$(command -v nologin || echo /usr/sbin/nologin)" boosty-downloader
fi
install -d -m 0750 -o root -g boosty-downloader "$ETC"
install -d -m 0700 -o boosty-downloader -g boosty-downloader "$DATA"
install -d -m 0750 -o root -g boosty-downloader "$ETC/tls"
[[ ! -L "$ETC/environment" && ! -L "$ETC/public-host" ]] ||
  die 'Симлинк в конфигурации /etc/boosty-downloader запрещён'

ask() {
  local label="$1" default="$2" answer=''
  if confirm_tty; then
    read -r -p "$label [$default]: " answer </dev/tty || return 1
  fi
  printf '%s' "${answer:-$default}"
}
valid_host() {
  python3 - "$1" <<'PY'
import ipaddress,re,sys
s=sys.argv[1]
try:
    ipaddress.ip_address(s)
    sys.exit(0)
except ValueError: pass
if not s or len(s)>253 or len(s)<3:
    sys.exit(1)
labels=s.split('.')
if len(labels)<2 or any(not re.fullmatch(r'[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?', p) for p in labels):
    sys.exit(1)
PY
}
valid_port() {
  [[ "$1" =~ ^[0-9]{1,5}$ ]] && ((10#$1 >= 1024 && 10#$1 <= 65535))
}
local_ip() {
  python3 - "$1" <<'PY'
import ipaddress,sys
try:
    a=ipaddress.ip_address(sys.argv[1])
except ValueError:
    sys.exit(1)
sys.exit(0 if a.is_private or a.is_loopback or a.is_link_local else 1)
PY
}
default_tls() {
  if local_ip "$PUBLIC_HOST"; then printf http
  elif [[ "$PUBLIC_HOST" == *:* || "$PUBLIC_HOST" =~ ^[0-9.]+$ ]]; then printf selfsigned
  else printf letsencrypt
  fi
}
step 3 'Адрес панели и учётная запись'
if [[ ! -f "$ETC/environment" ]]; then
  if [[ -n "${BD_PUBLIC_HOST:-}" ]]; then
    PUBLIC_HOST="$BD_PUBLIC_HOST"
  else
    confirm_tty || die 'Для установки без терминала укажите BD_PUBLIC_HOST'
    say 'Введите IP или домен, по которому будете открывать панель.'
    say 'Для локального режима явно укажите 127.0.0.1 или ::1.'
    while true; do
      read -r -p 'IP / домен: ' PUBLIC_HOST </dev/tty || exit 1
      if valid_host "$PUBLIC_HOST"; then break; fi
      say 'Некорректный адрес. Введите IP или доменное имя без https://.'
    done
  fi
  valid_host "$PUBLIC_HOST" || die 'Недопустимый IP-адрес или домен'
  PORT="${BD_PORT:-}"
  if [[ -z "$PORT" ]]; then
    while true; do
      local_default=8443
      if [[ "${BD_TLS_MODE:-$(default_tls)}" == http ]]; then local_default=8080; fi
      PORT="$(ask 'Порт панели (TCP)' "$local_default")"
      if valid_port "$PORT"; then break; fi
      say 'Допустимый диапазон: 1024–65535.'
    done
  fi
  valid_port "$PORT" || die 'Порт должен быть от 1024 до 65535'
  PORT=$((10#$PORT))
  USERNAME="${BD_ADMIN_USER:-admin}"
  [[ "$USERNAME" =~ ^[A-Za-z0-9_.-]{3,32}$ ]] || die 'Логин администратора: 3–32 латинских символа, цифры, точка, дефис или подчёркивание'
  PASSWORD="${BD_ADMIN_PASSWORD:-$(openssl rand -hex 18)}"
  [[ ${#PASSWORD} -ge 6 && ${#PASSWORD} -le 1024 && "$PASSWORD" =~ ^[A-Za-z0-9_.-]+$ ]] ||
    die 'Пароль: 6–1024 латинских букв, цифр, точек, дефисов или подчёркиваний'
  SECRET="$(openssl rand -base64 32 | tr -d '\n')"
  case "$PUBLIC_HOST" in
    127.0.0.1) LISTEN="127.0.0.1:$PORT";;
    ::1) LISTEN="[::1]:$PORT";;
    *) LISTEN=":$PORT";;
  esac
  tmp_env="$WORK/environment"
  cat >"$tmp_env" <<ENV
BD_LISTEN="$LISTEN"
BD_PORT="$PORT"
BD_DATA_DIR="$DATA"
BD_ADMIN_USER="$USERNAME"
BD_ADMIN_PASSWORD="$PASSWORD"
BD_SECRET_KEY="$SECRET"
BD_TLS_CERT="$ETC/tls/fullchain.pem"
BD_TLS_KEY="$ETC/tls/privkey.pem"
ENV
  install -m 0640 -o root -g boosty-downloader "$tmp_env" "$ETC/environment"
  printf '%s\n' "$PUBLIC_HOST" > "$ETC/public-host"
  chown root:boosty-downloader "$ETC/public-host"
  chmod 0640 "$ETC/public-host"
  NEW_ADMIN=1
  say "Администратор: $USERNAME (пароль будет показан после проверки запуска)."
else
  # Only root can modify this file (0640); preserve existing secrets.
  [[ -f "$ETC/environment" ]] || die 'Конфигурация должна быть обычным файлом'
  # shellcheck disable=SC1091
  set -a; source "$ETC/environment"; set +a
  PORT="${BD_PORT:-}"
  PUBLIC_HOST="$(cat "$ETC/public-host" 2>/dev/null || echo 127.0.0.1)"
  valid_port "$PORT" && valid_host "$PUBLIC_HOST" ||
    die 'Существующая конфигурация содержит неправильный адрес или порт'
  # Repair only the legacy IPv6 loopback mismatch; never widen a private bind.
  if [[ "$PUBLIC_HOST" == ::1 && "${BD_LISTEN:-}" == "127.0.0.1:$PORT" ]]; then
    sed "s/^BD_LISTEN=.*/BD_LISTEN=\"[::1]:$PORT\"/" "$ETC/environment" > "$WORK/environment"
    install -m 0640 -o root -g boosty-downloader "$WORK/environment" "$ETC/environment"
    say 'Исправлена привязка IPv6 localhost.'
  fi
  say 'Существующая конфигурация и учётные данные сохранены.'
fi
VIDEO_ACCEL="${BD_VIDEO_ACCEL:-$(cat "$ETC/video-mode" 2>/dev/null || echo none)}"
case "$VIDEO_ACCEL" in none|amd|intel|nvidia) ;; *) die 'BD_VIDEO_ACCEL: none, amd, intel, nvidia' ;; esac
if [[ "$MODE" == native && "$VIDEO_ACCEL" != none ]]; then
  bash "$ROOT/deploy/boosty-video-deps" "$VIDEO_ACCEL"
fi

step 4 'Протокол панели и сертификаты'
cert="$ETC/tls/fullchain.pem"
key="$ETC/tls/privkey.pem"
saved_tls="$(cat "$ETC/tls/mode" 2>/dev/null || true)"
if [[ -z "$saved_tls" && -s "$cert" && -s "$key" ]]; then saved_tls=existing; fi
TLS_MODE="${BD_TLS_MODE:-$saved_tls}"
# Ordinary reinstalls retain transport and certificates. A failed initial
# install (no installed mode) may choose another transport on retry.
if [[ "$oldmode" != none && -n "$saved_tls" && -n "${BD_TLS_MODE:-}" && "$TLS_MODE" != "$saved_tls" ]]; then
  die 'Рабочая установка сохраняет протокол; смена требует отдельной миграции. Не удаляйте данные.'
fi
if [[ -z "$TLS_MODE" ]]; then
  suggested="$(default_tls)"
  if confirm_tty; then
    say '  1  Самоподписанный HTTPS'
    say '  2  Собственные PEM-файлы'
    say '  3  Let’s Encrypt (домен, доступный TCP 80)'
    say '  4  HTTP без сертификата (локальная сеть / reverse proxy)'
    case "$suggested" in http) default_choice=4;; letsencrypt) default_choice=3;; *) default_choice=1;; esac
    while true; do
      choice="$(ask 'Протокол' "$default_choice")"
      case "$choice" in 1) TLS_MODE=selfsigned; break;; 2) TLS_MODE=existing; break;; 3) TLS_MODE=letsencrypt; break;; 4) TLS_MODE=http; break;; *) say 'Выберите 1–4.';; esac
    done
  else TLS_MODE="$suggested"; fi
fi
case "$TLS_MODE" in http|selfsigned|existing|letsencrypt) ;; *) die 'BD_TLS_MODE: http, selfsigned, existing, letsencrypt';; esac
SCHEME=https
if [[ "$TLS_MODE" == http ]]; then
  SCHEME=http
  say 'HTTP: сертификат не нужен. Пароли и сессии не шифруются; используйте доверенную сеть или HTTPS-прокси.'
  # A released binary predating HTTP support must not be used by accident.
  if [[ "$MODE" == native && -z "${BD_NATIVE_BINARY:-}" ]]; then
    if [[ "$selected_tag" == dev ]]; then
      BD_BUILD_FROM_SOURCE=1
    else
      grep -q 'BD_HTTP' "$ROOT/cmd/boosty-downloader/main.go" ||
        die 'Выбранный стабильный релиз не поддерживает HTTP; выберите актуальный dev'
    fi
  fi
elif [[ -s "$cert" && -s "$key" && "$TLS_MODE" == "$saved_tls" ]]; then
  say 'Существующие сертификаты HTTPS сохранены.'
elif [[ -e "$cert" || -e "$key" ]]; then
  die 'Найдена другая или неполная TLS-пара. Не заменяйте её без отдельной миграции.'
else
  case "$TLS_MODE" in
    selfsigned)
      if [[ "$PUBLIC_HOST" == *:* || "$PUBLIC_HOST" =~ ^[0-9.]+$ ]]; then san="IP:$PUBLIC_HOST"
      else san="DNS:$PUBLIC_HOST"; fi
      openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 365 \
        -subj '/CN=Boosty Downloader' -addext "subjectAltName=$san" \
        -keyout "$key" -out "$cert" >/dev/null 2>&1 ||
        die 'Не удалось создать самоподписанный сертификат'
      say 'HTTPS: самоподписанный сертификат (предупреждение браузера ожидаемо).'
      ;;
    existing)
      crt="${BD_EXISTING_CERT:-}"
      pemkey="${BD_EXISTING_KEY:-}"
      if [[ -z "$crt" ]]; then crt="$(ask 'Путь к сертификату PEM' '')"; fi
      if [[ -z "$pemkey" ]]; then pemkey="$(ask 'Путь к ключу PEM' '')"; fi
      [[ -f "$crt" && -f "$pemkey" ]] || die 'Нет указанных файлов PEM'
      openssl x509 -in "$crt" -noout >/dev/null 2>&1 || die 'Недопустимый сертификат PEM'
      openssl pkey -in "$pemkey" -noout >/dev/null 2>&1 || die 'Недопустимый TLS-ключ PEM'
      certpub="$(openssl x509 -in "$crt" -pubkey -noout | openssl pkey -pubin -outform DER 2>/dev/null | sha256sum | cut -d' ' -f1)"
      keypub="$(openssl pkey -in "$pemkey" -pubout -outform DER 2>/dev/null | sha256sum | cut -d' ' -f1)"
      [[ "$certpub" == "$keypub" ]] || die 'Сертификат и приватный ключ не совпадают'
      install -m 0640 -o root -g boosty-downloader "$crt" "$cert"
      install -m 0640 -o root -g boosty-downloader "$pemkey" "$key"
      ;;
    letsencrypt)
      [[ "$PUBLIC_HOST" == *.* && "$PUBLIC_HOST" != *:* && ! "$PUBLIC_HOST" =~ ^[0-9.]+$ ]] ||
        die 'Для этого режима Let’s Encrypt необходим домен'
      python3 - "$PUBLIC_HOST" <<'PY' || die 'Домен не разрешается в публичные адреса; проверьте DNS A/AAAA'
import socket,ipaddress,sys
try:
    addresses=sorted({x[4][0] for x in socket.getaddrinfo(sys.argv[1],80,type=socket.SOCK_STREAM)})
except OSError:
    sys.exit(1)
print("DNS: "+", ".join(addresses))
sys.exit(0 if addresses and all(ipaddress.ip_address(a).is_global for a in addresses) else 1)
PY
      say 'Проверьте, что DNS A/AAAA указывают на VPS или его обратный прокси; TCP 80 должен быть доступен извне.'
      webroot="${BD_ACME_WEBROOT:-}"
      acme_args=(--standalone)
      if [[ -z "$webroot" ]] && ! python3 - <<'PY'
import socket,sys
sockets=[]
for family,addr in [(socket.AF_INET,("0.0.0.0",80)),(socket.AF_INET6,("::",80))]:
    try:
        s=socket.socket(family,socket.SOCK_STREAM)
    except OSError:
        if family==socket.AF_INET6: continue
        raise
    sockets.append(s)
    if family==socket.AF_INET6:
        s.setsockopt(socket.IPPROTO_IPV6,socket.IPV6_V6ONLY,1)
    try: s.bind(addr)
    except OSError: sys.exit(1)
PY
      then
        say 'TCP 80 уже занят. Существующий веб-сервер не будет остановлен.'
        if command -v ss >/dev/null; then ss -ltnp 'sport = :80' || true; fi
        say 'Настройте выдачу /.well-known/acme-challenge/ из webroot вашего сайта.'
        webroot="$(ask 'Каталог webroot (пусто — отменить)' '')"
        [[ -n "$webroot" ]] || die 'Укажите BD_ACME_WEBROOT или выберите HTTP/собственный сертификат'
      fi
      if [[ -n "$webroot" ]]; then
        [[ "$webroot" == /* && -d "$webroot" ]] || die 'BD_ACME_WEBROOT должен быть существующим абсолютным каталогом'
        challenge="$webroot/.well-known/acme-challenge"
        (umask 022; mkdir -p -- "$challenge")
        token="$(openssl rand -hex 24)"
        probe_file="$challenge/boosty-probe-$token"
        # Create a unique public probe, never overwrite a web-server file.
        (umask 022; set -o noclobber; printf '%s' "$token" > "$probe_file") || die 'Не удалось создать файл проверки webroot'
        probe_result="$(curl --noproxy '*' -fsS --connect-timeout 5 --max-time 10 "http://$PUBLIC_HOST/.well-known/acme-challenge/boosty-probe-$token" || true)"
        rm -f -- "$probe_file"
        [[ "$probe_result" == "$token" ]] || die 'HTTP-01: файл webroot недоступен по домену на TCP 80. Проверьте vhost, DNS и файрволл'
        acme_args=(--webroot -w "$webroot")
        say 'Проверка webroot пройдена; окончательную внешнюю проверку выполнит Let’s Encrypt.'
      fi
      require_command certbot certbot
      certbot certonly "${acme_args[@]}" --non-interactive --agree-tos \
        --register-unsafely-without-email --cert-name boosty-downloader \
        --config-dir "$ETC/acme" --work-dir "$DATA/acme-work" \
        --logs-dir "$DATA/acme-logs" -d "$PUBLIC_HOST" ||
        die 'Let’s Encrypt: проверьте DNS, доступность TCP 80 извне и журнал acme-logs/letsencrypt.log'
      install -m 0640 -o root -g boosty-downloader \
        "$ETC/acme/live/boosty-downloader/fullchain.pem" "$cert"
      install -m 0640 -o root -g boosty-downloader \
        "$ETC/acme/live/boosty-downloader/privkey.pem" "$key"
      ;;
  esac
  chown root:boosty-downloader "$cert" "$key"
  chmod 0640 "$cert" "$key"
fi
# TLS is still fail-closed by default in the executable. Only explicit
# BD_HTTP=1 disables it; the environment is also read by Docker.
sed '/^BD_HTTP=/d' "$ETC/environment" > "$WORK/transport-env"
if [[ "$SCHEME" == http ]]; then
  printf 'BD_HTTP=1\n' >> "$WORK/transport-env"
else
  printf 'BD_HTTP=0\n' >> "$WORK/transport-env"
fi
install -m 0640 -o root -g boosty-downloader "$WORK/transport-env" "$ETC/environment"
printf '%s\n' "$TLS_MODE" > "$ETC/tls/mode"
chown root:boosty-downloader "$ETC/tls/mode"
chmod 0640 "$ETC/tls/mode"

release_binary() {
  local arch name url tag expected actual
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;;
    *) die 'Native поддерживает x86_64 и aarch64' ;;
  esac
  name="boosty-downloader-linux-$arch"
  if [[ -n "${BD_NATIVE_BINARY:-}" ]]; then
    [[ -f "$BD_NATIVE_BINARY" && "${BD_NATIVE_SHA256:-}" =~ ^[a-fA-F0-9]{64}$ ]] ||
      die 'Для BD_NATIVE_BINARY требуется файл и BD_NATIVE_SHA256'
    install -m 0755 "$BD_NATIVE_BINARY" "$WORK/boosty-downloader"
    actual="$(sha256sum "$WORK/boosty-downloader" | cut -d' ' -f1)"
    [[ "$actual" == "${BD_NATIVE_SHA256,,}" ]] || die 'SHA-256 собственного бинарника не совпадает'
    return 0
  fi
  tag="$selected_tag"
  url="https://github.com/SawaMEN/boosty_downloader/releases/download/$tag"
  if ! curl -fLsS --retry 2 --connect-timeout 12 --max-time 70 \
    "$url/SHA256SUMS" -o "$WORK/SHA256SUMS"; then
    [[ -z "${BD_RELEASE_TAG:-}" ]] || die "Выбранный релиз недоступен"
    return 1
  fi
  local build_sha
  build_sha="$(awk '$1=="#" && $2=="commit" {print $3}' "$WORK/SHA256SUMS")"
  [[ "$build_sha" =~ ^[a-f0-9]{40}$ ]] || die "Некорректный идентификатор сборки"
  if [[ "$tag" != dev ]]; then
    [[ "$build_sha" == "$stable_sha" ]] || die 'Манифест стабильного релиза изменился'
  fi
  curl -fLsS --retry 2 --connect-timeout 12 --max-time 90 \
    "$url/$name" -o "$WORK/$name" || die 'Не удалось скачать бинарник релиза'
  expected="$(awk -v f="$name" '$2==f {print $1}' "$WORK/SHA256SUMS")"
  actual="$(sha256sum "$WORK/$name" | cut -d ' ' -f1)"
  [[ "$expected" =~ ^[a-f0-9]{64}$ && "$actual" == "$expected" ]] ||
    die 'Контрольная сумма релиза не совпала! Отмена установки.'
  install -m 0755 "$WORK/$name" "$WORK/boosty-downloader"
  if [[ "$tag" == dev ]]; then RELEASE_ID="dev-$build_sha"; else RELEASE_ID="$tag"; fi
}

go_binary() {
  local existing='' arch json version filename expected actual dest
  if command -v go >/dev/null; then
    existing="$(command -v go)"
    if "$existing" version | grep -Eq 'go1\.(2[3-9]|[3-9][0-9])\.'; then
      printf '%s' "$existing"
      return 0
    fi
  fi
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;;
    *) die 'Для сборки требуется amd64 или arm64' ;;
  esac
  say 'Загрузка актуального стабильного Go с go.dev (SHA-256 обязателен)...' >&2
  json="$WORK/go-versions.json"
  curl -fLsS --retry 3 --connect-timeout 12 \
    'https://go.dev/dl/?mode=json' -o "$json" ||
    die 'Не удалось определить версию Go; установите Go >= 1.23 вручную'
  read -r version filename expected < <(python3 - "$json" "$arch" <<'PY'
import json,sys
data=json.load(open(sys.argv[1],encoding='utf-8'))
for release in data:
    if not release.get('stable'): continue
    for item in release.get('files',[]):
        if item.get('os')=='linux' and item.get('arch')==sys.argv[2] and item.get('kind')=='archive':
            print(release['version'],item['filename'],item['sha256'])
            sys.exit(0)
sys.exit(1)
PY
  )
  [[ "$version" =~ ^go1\.(2[3-9]|[3-9][0-9])\.[0-9]+$ &&
     "$filename" =~ ^go[0-9.]+\.linux-(amd64|arm64)\.tar\.gz$ &&
     "$expected" =~ ^[a-f0-9]{64}$ ]] ||
    die 'Невозможно проверить архив Go'
  dest="/opt/boosty-downloader-go/$version"
  if [[ ! -x "$dest/go/bin/go" ]]; then
    [[ ! -e "$dest" ]] || die 'На диске имеется повреждённый каталог Go; удалите его вручную после проверки'
    mkdir -p /opt/boosty-downloader-go
    curl -fLsS --retry 3 --connect-timeout 12 \
      "https://go.dev/dl/$filename" -o "$WORK/go.tar.gz" ||
      die 'Не удалось загрузить архив Go'
    actual="$(sha256sum "$WORK/go.tar.gz" | cut -d ' ' -f1)"
    [[ "$actual" == "$expected" ]] || die 'SHA-256 официального Go не совпадает'
    local stage="$WORK/go-extract"
    mkdir -p "$stage"
    tar -xzf "$WORK/go.tar.gz" -C "$stage"
    [[ -x "$stage/go/bin/go" ]] || die 'Архив Go повреждён'
    mv "$stage" "$dest"
  fi
  printf '%s' "$dest/go/bin/go"
}

health() {
  local n probe=127.0.0.1
  if [[ "$PUBLIC_HOST" == ::1 || ( "$MODE" == docker && "$PUBLIC_HOST" == *:* ) ]]; then probe='[::1]'; fi
  for n in $(seq 1 30); do
    if curl --noproxy '*' -kfsS --connect-timeout 2 --max-time 3 \
      "$SCHEME://$probe:$PORT/healthz" >/dev/null 2>&1; then return 0; fi
    sleep 2
  done
  return 1
}

compose() {
  local -a files=(-f "$PROJECT/compose.yaml")
  case "$VIDEO_ACCEL" in
    amd|intel) files+=(-f "$PROJECT/compose.gpu-amd.yaml") ;;
    nvidia) files+=(-f "$PROJECT/compose.gpu-nvidia.yaml") ;;
  esac
  docker compose --project-name boosty-downloader --project-directory "$PROJECT" "${files[@]}" "$@"
}

native_install() {
  if [[ "${BD_BUILD_FROM_SOURCE:-0}" == 1 ]]; then
    say 'Сборка из исходников...'
    local go; go="$(go_binary)"
    (cd "$ROOT" && CGO_ENABLED=0 "$go" build -trimpath -ldflags='-s -w' \
      -o "$WORK/boosty-downloader" ./cmd/boosty-downloader)
  elif ! release_binary; then
    say 'Опубликованный релиз не найден; сборка из исходников...'
    local go; go="$(go_binary)"
    (cd "$ROOT" && CGO_ENABLED=0 "$go" build -trimpath -ldflags='-s -w' \
      -o "$WORK/boosty-downloader" ./cmd/boosty-downloader)
  else
    say 'Бинарник релиза загружен и проверен по SHA-256.'
  fi
  [[ -s "$WORK/boosty-downloader" ]] || die 'Бинарник не создан'
  "$WORK/boosty-downloader" dbcheck --help >/dev/null 2>&1 ||
    die 'Бинарник не содержит встроенную утилиту dbcheck'
  local previous=''
  if [[ -f "$BIN" ]]; then
    cp -p "$BIN" "$WORK/old-binary"
    previous="$WORK/old-binary"
  fi
  install -d -m 0755 /usr/local/boosty-downloader
  install -m 0755 "$WORK/boosty-downloader" "$BIN.new"
  if [[ "$oldmode" == docker && -f "$PROJECT/compose.yaml" ]]; then
    compose down || die 'Не удалось остановить прежний Docker-контейнер'
  fi
  mv -f "$BIN.new" "$BIN"
  install -m 0644 "$ROOT/deploy/systemd/boosty-downloader.service" "$SERVICE"
  systemctl daemon-reload
  if ! systemctl enable boosty-downloader.service ||
     ! systemctl restart boosty-downloader.service ||
     ! health; then
    say 'Новая версия не прошла проверку. Журнал запуска:' >&2
    journalctl -u boosty-downloader.service -n 35 --no-pager >&2 || true
    say 'Восстанавливаем прежнюю версию...' >&2
    systemctl stop boosty-downloader.service >/dev/null 2>&1 || true
    if [[ -n "$previous" ]]; then
      install -m 0755 "$previous" "$BIN.new"
      mv -f "$BIN.new" "$BIN"
      systemctl restart boosty-downloader.service || true
    elif [[ "$oldmode" == docker ]]; then
      systemctl disable boosty-downloader.service >/dev/null 2>&1 || true
      compose up -d || true
    fi
    die 'Установка native не завершена, прежние данные сохранены'
  fi
  if [[ -n "$previous" ]]; then cp -p "$previous" "$BIN.prev"; fi
  # Keep the old command name for scripts and rollback compatibility,
  # deriving it exclusively from the same verified unified executable.
  if [[ -s /usr/local/bin/boosty-dbcheck ]]; then
    cp -p /usr/local/bin/boosty-dbcheck /usr/local/bin/boosty-dbcheck.prev
    rm -f /usr/local/bin/boosty-dbcheck.prev-absent
  else
    rm -f /usr/local/bin/boosty-dbcheck.prev
    touch /usr/local/bin/boosty-dbcheck.prev-absent
  fi
  install -m 0755 "$WORK/boosty-downloader" /usr/local/bin/boosty-dbcheck.new
  mv -fT /usr/local/bin/boosty-dbcheck.new /usr/local/bin/boosty-dbcheck
}

docker_install() {
  STAGE="$(mktemp -d /opt/.boosty-install-XXXXXXXX)"
  install -d -m 0755 "$STAGE/deploy/docker"
  cp -a "$ROOT/go.mod" "$ROOT/go.sum" "$ROOT/cmd" "$ROOT/internal" "$STAGE/"
  cp "$ROOT/deploy/docker/"*.yaml "$ROOT/deploy/docker/Dockerfile" "$STAGE/deploy/docker/"
  cp "$ROOT/deploy/docker/compose.yaml" "$STAGE/compose.yaml"
  cp "$ROOT/deploy/docker/compose.gpu-amd.yaml" "$STAGE/compose.gpu-amd.yaml"
  cp "$ROOT/deploy/docker/compose.gpu-nvidia.yaml" "$STAGE/compose.gpu-nvidia.yaml"
  local render_gid=0
  if [[ "$VIDEO_ACCEL" == amd || "$VIDEO_ACCEL" == intel ]]; then
    [[ -c /dev/dri/renderD128 ]] || die 'Нет /dev/dri/renderD128 для VA-API'
    render_gid="$(stat -c %g /dev/dri/renderD128)"
  fi
  local publish_ip='0.0.0.0'
  case "$PUBLIC_HOST" in
    127.0.0.1) publish_ip='127.0.0.1';;
    ::1) publish_ip='[::1]';;
    *:*) publish_ip='[::]';;
  esac
  printf 'BD_UID=%s\nBD_GID=%s\nBD_PORT=%s\nBD_PUBLISH_IP=%s\nBD_RENDER_GID=%s\n' \
    "$(id -u boosty-downloader)" "$(id -g boosty-downloader)" "$PORT" "$publish_ip" "$render_gid" \
    > "$STAGE/.env"
  chmod 0600 "$STAGE/.env"
  say 'Проверка новой конфигурации Compose до остановки службы...'
  local -a stagefiles=(-f "$STAGE/compose.yaml")
  case "$VIDEO_ACCEL" in
    amd|intel) stagefiles+=(-f "$STAGE/compose.gpu-amd.yaml") ;;
    nvidia) stagefiles+=(-f "$STAGE/compose.gpu-nvidia.yaml") ;;
  esac
  docker compose --project-name boosty-downloader --project-directory "$STAGE" "${stagefiles[@]}" config --quiet ||
    die 'Новая конфигурация Docker Compose некорректна'
  say 'Сборка Docker-кандидата без остановки рабочей версии...'
  docker build -f "$STAGE/deploy/docker/Dockerfile" -t boosty-downloader:install-candidate "$STAGE"
  if docker image inspect boosty-downloader:local >/dev/null 2>&1; then
    docker tag boosty-downloader:local boosty-downloader:install-rollback
    RESTORE_IMAGE=1
  fi
  local had_project=0
  if [[ -e "$PROJECT" ]]; then
    [[ -d "$PROJECT" && ! -L "$PROJECT" ]] || die 'Каталог Docker не является обычной папкой'
    BACKUP_PROJECT="$(mktemp -d /opt/.boosty-previous-XXXXXXXX)"
    rmdir "$BACKUP_PROJECT"
    had_project=1
    mv -T "$PROJECT" "$BACKUP_PROJECT"
  fi
  if ! mv -T "$STAGE" "$PROJECT"; then
    if ((had_project)); then mv -T "$BACKUP_PROJECT" "$PROJECT" || true; fi
    die 'Не удалось заменить каталог Docker; прежний каталог сохранён'
  fi
  STAGE=''
  docker tag boosty-downloader:install-candidate boosty-downloader:local ||
    die 'Не удалось включить новый Docker-образ'
  if [[ "$oldmode" == native ]]; then systemctl stop boosty-downloader.service; fi
  if ! compose up -d --force-recreate || ! health; then
    say 'Docker не прошёл проверку. Журнал запуска:' >&2
    compose logs --tail 35 >&2 || true
    say 'Восстанавливаем прежнюю версию...' >&2
    compose down >/dev/null 2>&1 || true
    if ((RESTORE_IMAGE)); then
      docker tag boosty-downloader:install-rollback boosty-downloader:local
    fi
    if ((had_project)); then
      rm -rf -- "$PROJECT"
      mv -T "$BACKUP_PROJECT" "$PROJECT"
    fi
    if [[ "$oldmode" == native ]]; then
      systemctl start boosty-downloader.service || true
    elif [[ "$oldmode" == docker && $had_project -eq 1 ]]; then
      compose up -d --force-recreate || true
    fi
    die 'Установка Docker не завершена, прежние данные сохранены'
  fi
  if [[ "$oldmode" == native ]]; then
    systemctl disable boosty-downloader.service >/dev/null 2>&1 || true
  fi
  if ((had_project)); then rm -rf -- "$BACKUP_PROJECT"; fi
}

step 5 'Сборка / скачивание и запуск'
if [[ "$MODE" == native ]]; then native_install; else docker_install; fi
step 6 'Настройка управления и автоматических обновлений'
install -m 0755 "$ROOT/deploy/boosty-downloader-manager" /usr/local/bin/bdy.new
mv -f /usr/local/bin/bdy.new /usr/local/bin/bdy
printf '%s\n' "$VIDEO_ACCEL" > "$ETC/video-mode"
printf '%s\n' "$MODE" > "$ETC/mode"
if [[ -s "$ETC/installed-release" ]]; then
  # The previous version has already been saved as a rollback binary/image.
  # Record its identity before overwriting the current release marker.
  old_release="$(cat "$ETC/installed-release")"
  if [[ "$old_release" =~ ^(v[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9.-]+)?|edge-[a-f0-9]{12}|dev-[a-f0-9]{40})$ ]]; then
    printf '%s\n' "$old_release" > "$ETC/installed-release.prev"
    chmod 0640 "$ETC/installed-release.prev"
  fi
fi
if [[ -n "$RELEASE_ID" && ( "$MODE" == native || "$selected_tag" != dev ) ]]; then
  printf '%s\n' "$RELEASE_ID" > "$ETC/installed-release"
  chmod 0640 "$ETC/installed-release"
else
  # Distinguish a clean source build from a published dev binary.
  source_sha="$(git -C "$ROOT" rev-parse --verify HEAD 2>/dev/null || true)"
  if [[ "$source_sha" =~ ^[a-f0-9]{40}$ ]] && [[ -z "$(git -C "$ROOT" status --porcelain 2>/dev/null)" ]]; then
    printf 'edge-%s\n' "${source_sha:0:12}" > "$ETC/installed-release"
    chmod 0640 "$ETC/installed-release"
  else
    rm -f -- "$ETC/installed-release"
  fi
fi
chown root:boosty-downloader "$ETC/video-mode" "$ETC/mode"
chmod 0640 "$ETC/video-mode" "$ETC/mode"

if [[ "$(cat "$ETC/tls/mode" 2>/dev/null || echo '')" == letsencrypt ]]; then
  install -m 0755 "$ROOT/deploy/boosty-downloader-cert-renew" /usr/local/bin/bdy-cert-renew
  install -m 0644 "$ROOT/deploy/systemd/boosty-downloader-cert-renew.service" /etc/systemd/system/
  install -m 0644 "$ROOT/deploy/systemd/boosty-downloader-cert-renew.timer" /etc/systemd/system/
  systemctl daemon-reload
  systemctl enable --now boosty-downloader-cert-renew.timer
else
  systemctl disable --now boosty-downloader-cert-renew.timer >/dev/null 2>&1 || true
fi
install -m 0755 "$ROOT/deploy/boosty-auto-update" /usr/local/bin/bdy-auto-update
install -m 0644 "$ROOT/deploy/systemd/boosty-downloader-update.service" /etc/systemd/system/
systemctl daemon-reload
/usr/local/bin/bdy-auto-update --enable-web ||
  say 'Предупреждение: проверьте запуск таймера и веб-службы обновлений.'

display="$PUBLIC_HOST"
[[ "$display" == *:* ]] && display="[$display]"
step 7 'Готовность панели'
say '────────────────────────────────────────────────────────'
say "[ OK ] Установлен режим: $MODE"
if [[ "${NEW_ADMIN:-0}" == 1 ]]; then
  say "Логин: $USERNAME"
  say "Пароль: $PASSWORD"
  say 'Сохраните пароль. В дальнейшем его можно сбросить командой sudo bdy reset-password.'
fi
say "Панель: $SCHEME://$display:$PORT/"
if [[ "$PUBLIC_HOST" == 127.0.0.1 || "$PUBLIC_HOST" == ::1 ]]; then
  say 'ВНИМАНИЕ: панель доступна только локально; с другого устройства используйте SSH-туннель.'
else
  say "Локальный $SCHEME проверен. Для внешнего доступа разрешите TCP $PORT в файрволле VPS и у провайдера."
fi
say 'Если страница не открывается: sudo bdy doctor'
say 'Если пароль утрачен: sudo bdy reset-password'
say 'Управление: sudo bdy'
say 'Данные и настройки обновление не удаляет.'
say '────────────────────────────────────────────────────────'
say 'Выполнено: 7/7. Осталось: проверить доступ к панели из браузера.'
