#!/usr/bin/env bash
# 用官方镜像里的 OpenSSL 生成 TLS 测试用的固定证书，写入 testdata/tls/。
# 生成结果已经提交进仓库，平时不需要重新生成；只有要改证书集合时才运行。
# 证书都是自签名或由测试 CA 签发，有效期 100 年，只用于握手测试，不校验。
#
# 用法：tools/tlsconf/gen-certs.sh
# 依赖：docker；镜像引用与 conformance/harness/constants.go 的 oracleImageAMD64 保持一致。

set -e
set -u

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
IMAGE="zlmediakit/zlmediakit@sha256:cc867b9458a4aec8e2d33ea0cbea74bdfc5ed68b96edf9d502fdd5fc6c902828"
OUT="${ROOT}/testdata/tls"

mkdir -p "${OUT}"
# 先清空旧文件，保证目录里只有这次生成的内容；trash 不一定装了，所以只删本脚本自己生成的文件类型。
find "${OUT}" -maxdepth 1 -type f \( -name '*.pem' -o -name '*.p12' \) -delete

docker run --rm --platform linux/amd64 -v "${OUT}:/out" --entrypoint sh "${IMAGE}" -c '
set -e
cd /out
DAYS=36500

# selfsigned <文件名> <subject> <ec|rsa>：自签名证书，证书在前、私钥在后，放在同一个 pem 里。
selfsigned() {
    name=$1; subj=$2; kind=$3
    if [ "$kind" = ec ]; then
        openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days $DAYS -subj "$subj" -keyout "$name.key" -out "$name.crt" 2>/dev/null
    else
        openssl req -x509 -newkey rsa:2048 -nodes -days $DAYS -subj "$subj" -keyout "$name.key" -out "$name.crt" 2>/dev/null
    fi
}

selfsigned exact "/CN=exact.example.com" ec
cat exact.crt exact.key > exact.pem

selfsigned single "/CN=single.example.com" ec
cat single.crt single.key > single.pem

selfsigned second "/CN=second.example.com" ec
cat second.crt second.key > second.pem

selfsigned hidden "/CN=hidden.example.com" ec
cat hidden.crt hidden.key > hidden.pem

selfsigned sub "/CN=sub.example.com" ec
cat sub.crt sub.key > sub.pem

# 私钥在前、证书在后。
selfsigned keyfirst "/CN=keyfirst.example.com" ec
cat keyfirst.key keyfirst.crt > keyfirst.pem

# 没有 CN 的证书：subject 里只有组织名。
selfsigned nocn "/O=NoCN" ec
cat nocn.crt nocn.key > nocn.pem

# 带完整链的通配符证书：测试 CA 签发 *.wild.example.com，文件里依次是叶子证书、CA 证书、私钥。
openssl req -x509 -newkey rsa:2048 -nodes -days $DAYS -subj "/CN=Test CA" -keyout ca.key -out ca.crt 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=*.wild.example.com" -keyout wild.key -out wild.csr 2>/dev/null
openssl x509 -req -in wild.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days $DAYS -out wild.crt 2>/dev/null
cat wild.crt ca.crt wild.key > wild.pem

# p12：一个空口令，一个带口令 secret。
selfsigned p12 "/CN=p12.example.com" rsa
openssl pkcs12 -export -in p12.crt -inkey p12.key -passout pass: -out p12.p12
openssl pkcs12 -export -in p12.crt -inkey p12.key -passout pass:secret -out p12-pass.p12

# 只有证书没有私钥、私钥和证书不匹配、垃圾文件、被截断的 pem。
cp exact.crt nokey.pem
cat exact.crt wild.key > mismatch.pem
echo "this is not a certificate" > garbage.pem
head -c 200 exact.pem > truncated.pem

rm -f *.crt *.key *.csr *.srl
chmod 644 *.pem *.p12
ls -1
'
echo "gen-certs.sh: 已写入 ${OUT}" >&2
