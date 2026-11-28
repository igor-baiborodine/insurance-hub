package pl.altkom.asc.lab.micronaut.poc.gateway;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;
import io.micronaut.context.ApplicationContext;
import io.micronaut.core.type.Argument;
import io.micronaut.http.HttpRequest;
import io.micronaut.http.HttpResponse;
import io.micronaut.http.HttpStatus;
import io.micronaut.http.client.HttpClient;
import io.micronaut.http.client.exceptions.HttpClientResponseException;
import io.micronaut.runtime.server.EmbeddedServer;
import io.micronaut.security.authentication.UserDetails;
import io.micronaut.security.token.jwt.generator.JwtTokenGenerator;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Nested;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestInstance;
import pl.altkom.asc.lab.micronaut.poc.payment.service.api.v1.PolicyAccountDto;

import java.io.IOException;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.util.Base64;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

import static org.assertj.core.api.Assertions.assertThat;

@TestInstance(TestInstance.Lifecycle.PER_CLASS)
public class PaymentGatewaySecurityIT {

    private final AtomicInteger paymentRequests = new AtomicInteger();
    private HttpServer paymentServer;
    private EmbeddedServer gatewayServer;
    private HttpClient gatewayClient;
    private String bearerToken;

    @BeforeAll
    void setup() throws IOException {
        paymentServer = HttpServer.create(new InetSocketAddress(InetAddress.getLoopbackAddress(), 0), 0);
        paymentServer.createContext("/payment/accounts", this::respondWithEmptyAccounts);
        paymentServer.start();

        byte[] secretBytes = new byte[64];
        new SecureRandom().nextBytes(secretBytes);
        String testSecret = Base64.getEncoder().encodeToString(secretBytes);

        Map<String, Object> properties = new HashMap<>();
        properties.put("micronaut.environments", "test");
        properties.put("micronaut.server.port", -1);
        properties.put("tracing.zipkin.enabled", false);
        properties.put(
                "micronaut.http.services.payment-service.urls",
                Collections.singletonList("http://127.0.0.1:" + paymentServer.getAddress().getPort()));
        properties.put("micronaut.security.token.jwt.signatures.secret.generator.secret", testSecret);

        gatewayServer = ApplicationContext.run(EmbeddedServer.class, properties);
        gatewayClient = gatewayServer.getApplicationContext()
                .createBean(HttpClient.class, gatewayServer.getURL());
        bearerToken = gatewayServer.getApplicationContext().getBean(JwtTokenGenerator.class)
                .generateToken(new UserDetails("payment-security", Collections.singletonList("TRI")), 60)
                .orElseThrow(() -> new IllegalStateException("Could not generate disposable test token"));
    }

    @AfterAll
    void cleanup() {
        if (gatewayClient != null) {
            gatewayClient.close();
        }
        if (gatewayServer != null) {
            gatewayServer.stop();
        }
        if (paymentServer != null) {
            paymentServer.stop(0);
        }
    }

    @Nested
    public class PaymentAccounts {

        @Test
        public void happyPath() {
            // given
            HttpRequest<?> request = HttpRequest.GET("/api/payments/accounts").bearerAuth(bearerToken);

            // when
            HttpResponse<List<PolicyAccountDto>> result = gatewayClient.toBlocking().exchange(
                    request,
                    Argument.listOf(PolicyAccountDto.class));

            // then
            assertThat(result.getStatus().getCode()).isEqualTo(HttpStatus.OK.getCode());
            assertThat(result.body()).isEmpty();
            assertThat(paymentRequests).hasValue(1);
        }

        @Test
        public void givenMissingAuthentication_thenRejectBeforeCallingPayment() {
            // given
            int requestsBeforeCall = paymentRequests.get();

            // when
            Throwable result = org.assertj.core.api.Assertions.catchThrowable(
                    () -> gatewayClient.toBlocking().exchange(HttpRequest.GET("/api/payments/accounts")));

            // then
            assertThat(result).isInstanceOf(HttpClientResponseException.class);
            assertThat(((HttpClientResponseException) result).getStatus().getCode())
                    .isEqualTo(HttpStatus.UNAUTHORIZED.getCode());
            assertThat(paymentRequests).hasValue(requestsBeforeCall);
        }
    }

    private void respondWithEmptyAccounts(HttpExchange exchange) throws IOException {
        byte[] response = "[]".getBytes(StandardCharsets.UTF_8);
        paymentRequests.incrementAndGet();
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.sendResponseHeaders(200, response.length);
        try (OutputStream body = exchange.getResponseBody()) {
            body.write(response);
        }
    }
}
