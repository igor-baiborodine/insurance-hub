package pl.altkom.asc.lab.micronaut.poc.gateway;

import com.sun.net.httpserver.HttpServer;
import io.micronaut.context.ApplicationContext;
import io.micronaut.runtime.server.EmbeddedServer;
import io.micronaut.security.authentication.UserDetails;
import io.micronaut.security.token.jwt.generator.JwtTokenGenerator;
import org.junit.jupiter.api.Test;

import java.net.InetSocketAddress;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.time.Duration;
import java.util.Base64;
import java.util.Collections;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

import static org.assertj.core.api.Assertions.assertThat;

class PaymentGatewayAccessIT {

    @Test
    void requiresAuthenticationAndReturnsTheKnownAccount() throws Exception {
        // given
        byte[] response = ("[{\"policyAccountNumber\":\"SYN-ACCOUNT\",\"policyNumber\":\"SYN-POLICY\","
                + "\"created\":1704067200000,\"updated\":1704067200000}]")
                .getBytes(StandardCharsets.UTF_8);
        AtomicInteger calls = new AtomicInteger();
        HttpServer backend = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        backend.createContext("/payment/accounts", exchange -> {
            calls.incrementAndGet();
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(200, response.length);
            try (var body = exchange.getResponseBody()) {
                body.write(response);
            }
        });
        backend.start();
        byte[] secret = new byte[64];
        new SecureRandom().nextBytes(secret);
        Map<String, Object> properties = Map.of(
                "micronaut.server.host", "127.0.0.1",
                "micronaut.server.port", -1,
                "tracing.zipkin.enabled", false,
                "micronaut.http.services.payment-service.urls",
                Collections.singletonList("http://127.0.0.1:" + backend.getAddress().getPort()),
                "micronaut.security.token.jwt.signatures.secret.generator.secret",
                Base64.getEncoder().encodeToString(secret)
        );

        try (EmbeddedServer gateway = ApplicationContext.run(EmbeddedServer.class, properties)) {
            String token = gateway.getApplicationContext().getBean(JwtTokenGenerator.class)
                    .generateToken(new UserDetails("synthetic-agent", Collections.singletonList("CAR")), 300)
                    .orElseThrow();
            HttpClient client = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(2)).build();
            URI uri = URI.create(gateway.getURL() + "/api/payments/accounts");

            // when
            var denied = client.send(HttpRequest.newBuilder(uri).timeout(Duration.ofSeconds(5)).build(),
                    HttpResponse.BodyHandlers.discarding());

            // then
            assertThat(denied.statusCode()).isEqualTo(401);
            assertThat(calls.get()).isZero();

            // when
            var result = client.send(HttpRequest.newBuilder(uri).timeout(Duration.ofSeconds(5))
                    .header("Authorization", "Bearer " + token).build(), HttpResponse.BodyHandlers.ofString());

            // then
            assertThat(result.statusCode()).isEqualTo(200);
            assertThat(result.body()).contains("\"policyAccountNumber\":\"SYN-ACCOUNT\"");
            assertThat(calls.get()).isEqualTo(1);
        } finally {
            backend.stop(0);
        }
    }
}
