#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/report.sh"
case_id=67
if [[ "${TC67_FULL_PQ:-0}" == 1 ]]; then case_id=68; fi
[[ "${TC_PAUSE:-0}" != 1 ]] || { echo "TC-67 does not support -pause" >&2; exit 2; }
for tool in openssl keytool mvn; do
    command -v "$tool" >/dev/null || { echo "TC-67 requires $tool" >&2; exit 2; }
done
airgap_init_test "$case_id"
mkdir -p "$HERE/tmp"
WORK="$(mktemp -d "$HERE/tmp/tc${case_id}.XXXXXX")"
chmod 0755 "$WORK"
mkdir -m 0755 "$WORK/bin" "$WORK/certs"
export TC_WORK="$WORK" TC67_JDK_IMAGE="${TC67_JDK_IMAGE:-eclipse-temurin:27-jdk}"
export TC67_KAFKA_IMAGE="localhost/$PROJECT-kafka:local"
compose() {
    local files=(-f "$HERE/docker-compose.tc67.yml")
    if (( case_id == 68 )); then files+=(-f "$HERE/docker-compose.tc68.yml"); fi
    docker compose -p "$PROJECT" "${files[@]}" "$@"
}
cleanup() {
    local rc=$?
    trap - EXIT
    if (( rc != 0 )); then
        compose logs --no-color >"$WORK/docker.log" 2>&1 || true
        echo "TC-67 failure artifacts retained at $WORK" >&2
    fi
    compose down -v --remove-orphans >/dev/null 2>&1 || rc=1
    if (( rc == 0 )); then
        rm -f "$WORK/bin/upstream" "$WORK/bin/downstream" "$WORK/pqkafka.test" \
            "$WORK/dedup.jar" "$WORK/log4j2.xml" "$WORK/certs/ca.key" "$WORK/certs/ca.crt" \
            "$WORK/certs/ca.srl" "$WORK/certs/broker.key" "$WORK/certs/broker.csr" \
            "$WORK/certs/broker.crt" "$WORK/certs/broker.ext" "$WORK/certs/broker.p12" \
            "$WORK/certs/client.key" "$WORK/certs/client.csr" "$WORK/certs/client.crt" \
            "$WORK/certs/store-password" "$WORK/certs/truststore.p12" \
            "$WORK/certs/upstream.crt" "$WORK/certs/upstream.key" \
            "$WORK/certs/downstream.crt" "$WORK/certs/downstream.key" \
            "$WORK/certs/client.p12"
        if (( case_id == 68 )); then
            rm -f "$WORK/providers/bctls.jar" "$WORK/providers/bcprov.jar" "$WORK/providers/bcutil.jar" "$WORK/providers/java.security"
            rmdir "$WORK/providers" || rc=1
        fi
        rmdir "$WORK/bin" "$WORK/certs" "$WORK" || rc=1
    fi
    docker image rm "$TC67_KAFKA_IMAGE" >/dev/null 2>&1 || true
    report_summary "TC-$case_id hybrid Kafka TLS end-to-end" "$rc" || true
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$ROOT"
case "$(docker info --format '{{.Architecture}}')" in
    aarch64|arm64) arch=arm64 ;;
    x86_64|amd64) arch=amd64 ;;
    *) echo "TC-67: unsupported Docker architecture" >&2; exit 2 ;;
esac
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$WORK/bin/" ./src/cmd/upstream ./src/cmd/downstream
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$WORK/pqkafka.test" ./tests/env/lib/pqkafkadocker
mvn -q -B -f "$ROOT/java-streams/pom.xml" package -DskipTests
version="$(mvn -q -f "$ROOT/java-streams/pom.xml" help:evaluate -Dexpression=project.version -DforceStdout)"
cp "$ROOT/java-streams/target/air-gap-deduplication-fat-$version.jar" "$WORK/dedup.jar"
cat >"$WORK/log4j2.xml" <<'EOF'
<Configuration status="WARN"><Appenders><Console name="console" target="SYSTEM_OUT"><PatternLayout pattern="%d %-5p %m%n"/></Console></Appenders><Loggers><Root level="info"><AppenderRef ref="console"/></Root></Loggers></Configuration>
EOF
if (( case_id == 68 )); then
    go run ./tests/env/lib/pqtlsfixture/kafka "$WORK/certs"
    mkdir -m 0755 "$WORK/providers"
    repo="$(mvn -q -f "$ROOT/java-streams/pom.xml" help:evaluate -Dexpression=settings.localRepository -DforceStdout)"
    for provider in bctls bcprov bcutil; do
        cp "$repo/org/bouncycastle/${provider}-jdk18on/1.87/${provider}-jdk18on-1.87.jar" "$WORK/providers/$provider.jar"
    done
    printf '%s\n' 'security.provider.13=org.bouncycastle.jce.provider.BouncyCastleProvider' \
        'security.provider.14=org.bouncycastle.jsse.provider.BouncyCastleJsseProvider' >"$WORK/providers/java.security"
    openssl pkcs12 -export -in "$WORK/certs/client.crt" -inkey "$WORK/certs/client.key" \
        -certfile "$WORK/certs/ca.crt" -name client -passout pass:changeit -out "$WORK/certs/client.p12"
else
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=tc67-ca \
    -keyout "$WORK/certs/ca.key" -out "$WORK/certs/ca.crt" >/dev/null 2>&1
openssl req -new -newkey rsa:2048 -nodes -subj /CN=kafka \
    -keyout "$WORK/certs/broker.key" -out "$WORK/certs/broker.csr" >/dev/null 2>&1
printf 'subjectAltName=DNS:kafka\nextendedKeyUsage=serverAuth\n' >"$WORK/certs/broker.ext"
openssl x509 -req -in "$WORK/certs/broker.csr" -CA "$WORK/certs/ca.crt" -CAkey "$WORK/certs/ca.key" \
    -CAcreateserial -out "$WORK/certs/broker.crt" -days 1 -extfile "$WORK/certs/broker.ext" >/dev/null 2>&1
openssl req -new -newkey rsa:2048 -nodes -subj /CN=tc67-client \
    -keyout "$WORK/certs/client.key" -out "$WORK/certs/client.csr" >/dev/null 2>&1
openssl x509 -req -in "$WORK/certs/client.csr" -CA "$WORK/certs/ca.crt" -CAkey "$WORK/certs/ca.key" \
    -CAcreateserial -out "$WORK/certs/client.crt" -days 1 >/dev/null 2>&1
fi
printf 'changeit\n' >"$WORK/certs/store-password"
openssl pkcs12 -export -in "$WORK/certs/broker.crt" -inkey "$WORK/certs/broker.key" \
    -certfile "$WORK/certs/ca.crt" -name kafka -passout pass:changeit -out "$WORK/certs/broker.p12"
keytool -importcert -noprompt -alias ca -file "$WORK/certs/ca.crt" \
    -keystore "$WORK/certs/truststore.p12" -storetype PKCS12 -storepass changeit >/dev/null 2>&1
chmod 0644 "$WORK/certs/broker.p12" "$WORK/certs/store-password" "$WORK/certs/truststore.p12"
docker build -q -t "$TC67_KAFKA_IMAGE" --build-arg "JDK_IMAGE=$TC67_JDK_IMAGE" \
    --build-arg "KAFKA_IMAGE=$KAFKA_IMAGE" - <"$HERE/Dockerfile.tc67"
compose run --rm -T tests
