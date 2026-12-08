package nu.sitia.airgap.streams;

import org.apache.logging.log4j.LogManager;
import org.junit.jupiter.api.Assumptions;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.attribute.PosixFileAttributeView;
import java.nio.file.attribute.PosixFilePermissions;
import java.util.concurrent.TimeUnit;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

class LogFilePermissionsTest {
    @Test
    void rollingFileAppenderCreatesGroupReadableLog(@TempDir Path temporaryDirectory) throws Exception {
        Assumptions.assumeTrue(
                Files.getFileAttributeView(Paths.get("."), PosixFileAttributeView.class) != null,
                "POSIX file permissions are required");

        Path productionConfig = findProductionConfig();
        Path logBase = temporaryDirectory.resolve("private/dedup");
        Path config = temporaryDirectory.resolve("log4j2.xml");
        String xml = new String(Files.readAllBytes(productionConfig), StandardCharsets.UTF_8)
                .replace("/var/log/airgap/dedup/dedup", logBase.toString());
        Files.write(config, xml.getBytes(StandardCharsets.UTF_8));

        Path childOutput = temporaryDirectory.resolve("child.out");
        Process process = new ProcessBuilder(
                Paths.get(System.getProperty("java.home"), "bin", "java").toString(),
                "-Dlog4j.configurationFile=" + config.toUri(),
                "-cp", System.getProperty("java.class.path"),
                Probe.class.getName())
                .redirectErrorStream(true)
                .redirectOutput(childOutput.toFile())
                .start();
        if (!process.waitFor(10, TimeUnit.SECONDS)) {
            process.destroyForcibly();
            process.waitFor();
            throw new AssertionError("Log4j probe timed out");
        }
        assertEquals(0, process.exitValue(),
                new String(Files.readAllBytes(childOutput), StandardCharsets.UTF_8));

        Path logFile = Paths.get(logBase + ".log");
        assertTrue(Files.exists(logFile), "the rolling appender did not create its log file");
        assertEquals(
                PosixFilePermissions.fromString("rw-r-----"),
                Files.getPosixFilePermissions(logFile));
    }

    private static Path findProductionConfig() throws IOException {
        for (Path directory = Paths.get("").toAbsolutePath(); directory != null;
                directory = directory.getParent()) {
            Path candidate = directory.resolve("config/log4j2.xml");
            if (Files.isRegularFile(candidate)) {
                return candidate;
            }
        }
        throw new IOException("could not locate config/log4j2.xml");
    }

    public static final class Probe {
        public static void main(String[] args) {
            LogManager.getLogger(Probe.class).info("log permission probe");
            LogManager.shutdown();
        }
    }
}
