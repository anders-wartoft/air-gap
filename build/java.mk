# ============================================================================
# Java Build
# ============================================================================

.PHONY: build-java java-clean

build-java: nfpm
	@echo "Building Java deduplication application..."
	set -e; cd java-streams; \
		mvn clean package -DskipTests -Dbuild.number=$(NEXT_BUILD_NUMBER); \
		set -- target/air-gap-deduplication-fat-*-linux-amd64.jar; \
		if [ "$$#" -ne 1 ] || [ ! -f "$$1" ]; then \
			echo "Expected exactly one Linux AMD64 deduplication JAR" >&2; exit 1; \
		fi; \
		cp "$$1" target/air-gap-deduplication-fat.jar; \
		cd ..; tests/scripts/verify-dedup-native-libraries.sh "java-streams/$$1"
	@echo "✅ Java JAR built: $(JAVA_TARGET_DIR)/air-gap-deduplication-fat-*.jar"

java-clean:
	cd java-streams && mvn clean
