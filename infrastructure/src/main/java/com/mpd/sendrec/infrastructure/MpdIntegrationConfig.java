package com.mpd.sendrec.infrastructure;

import java.net.URI;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import software.amazon.awscdk.Stack;
import software.amazon.awscdk.services.ecs.Secret;

/** Settings are dormant until a separately reviewed activation supplies every value. */
final class MpdIntegrationConfig {
  private MpdIntegrationConfig() {}

  static void apply(Stack scope, Map<String, String> environment, Map<String, Secret> secrets) {
    environment.put("MPD_IDENTITY_ENABLED", "false");
    environment.put("MPD_SERVICE_ENABLED", "false");
    environment.put("MPD_EVENTS_ENABLED", "false");
    environment.put("MPD_REQUIRE_PASSWORD", "true");
    // `mpdProcessingProgress` adds processing (conversion and transcript state, with the conversion
    // percent) to the MPD metadata response. Per-step retry is served whenever the integration is
    // active, whatever this says. An active deploy must state it, true or false, so a deploy that
    // leaves it out cannot quietly turn it off or change the application task definition.
    boolean active = isActive(scope);
    boolean progress = requiredSwitch(scope, active, "mpdProcessingProgress");
    environment.put("MPD_PROCESSING_PROGRESS_ENABLED", String.valueOf(progress));
    // `mpdWatchShare` sends video.playback_progress and adds watchedShare to
    // video.playback_completed (MPD-460). An mpd-api that does not know them rejects the event,
    // so it is required in the same way and stays off until the receiving mpd-api accepts both.
    boolean watchShare = requiredSwitch(scope, active, "mpdWatchShare");
    environment.put("MPD_WATCH_SHARE_ENABLED", String.valueOf(watchShare));
    Object legacyPublication = scope.getNode().tryGetContext("mpdLegacyPublication");
    boolean legacyEnabled = legacyPublication != null && requiredSwitch(scope, active, "mpdLegacyPublication");
    boolean resultDelivery = scope.getNode().tryGetContext("mpdResultDelivery") != null
        && requiredSwitch(scope, active, "mpdResultDelivery");
    if (!active) {
      if (scope.getNode().tryGetContext("mpdImportOwnerUserId") != null)
        throw new IllegalArgumentException("mpdImportOwnerUserId needs activateMpdIntegration=true");
      return;
    }
    String secretArn = required(scope, "mpdIntegrationSecretArn");
    if (!secretArn.matches("arn:aws:secretsmanager:ap-southeast-2:" + scope.getAccount() + ":secret:[A-Za-z0-9/_+=.@-]+"))
      throw new IllegalArgumentException("MPD integration secret must be explicitly supplied in the target account and region");
    var secret = software.amazon.awscdk.services.secretsmanager.Secret.fromSecretCompleteArn(scope, "MpdIntegrationSecret", secretArn);
    for (String name : List.of("MPD_COGNITO_ISSUER", "MPD_COGNITO_CLIENT_ID", "MPD_ACCESS_URL", "MPD_WORKSPACE_ID", "MPD_TENANT_ID",
        "MPD_ALLOWED_CLIENT_IDS", "MPD_ALLOWED_ORIGINS", "MPD_EVENT_RECEIVER_URL", "MPD_EVENT_KEY_ID")) {
      environment.put(name, required(scope, name));
    }
    for (String name : List.of("MPD_COGNITO_CLIENT_SECRET", "MPD_SESSION_ENCRYPTION_KEY", "MPD_SERVICE_TOKEN_HASHES", "MPD_EVENT_SIGNING_KEY")) {
      secrets.put(name, Secret.fromSecretsManager(secret, name));
    }
    if (resultDelivery) {
      // Pin the credential to the existing event receiver origin. The app supplies the fixed decision path.
      URI receiver = URI.create(environment.get("MPD_EVENT_RECEIVER_URL"));
      if (!"https".equals(receiver.getScheme()) || receiver.getHost() == null || receiver.getUserInfo() != null)
        throw new IllegalArgumentException("Result delivery requires an HTTPS event receiver");
      environment.put("MPD_RESULT_AUTHORITY_ORIGIN", "https://" + receiver.getAuthority());
      secrets.put("MPD_RESULT_AUTHORITY_TOKEN", Secret.fromSecretsManager(secret, "MPD_RESULT_AUTHORITY_TOKEN"));
    }
    if (legacyEnabled) {
      secrets.put("MPD_LEGACY_PUBLICATION_TOKEN_HASHES", Secret.fromSecretsManager(secret, "MPD_LEGACY_PUBLICATION_TOKEN_HASHES"));
    }
    environment.put("MPD_IDENTITY_ENABLED", "true");
    environment.put("MPD_SERVICE_ENABLED", "true");
    environment.put("MPD_EVENTS_ENABLED", "true");
    // SNDR-1's operator import: on only when a deploy names the SendRec user that owns the
    // imports, and then its token verifiers come from the same integration secret.
    Object owner = scope.getNode().tryGetContext("mpdImportOwnerUserId");
    if (owner != null) {
      if (!owner.toString().matches("[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}"))
        throw new IllegalArgumentException("mpdImportOwnerUserId must be a SendRec user id");
      environment.put("MPD_IMPORT_OWNER_USER_ID", owner.toString());
      secrets.put("MPD_IMPORT_TOKEN_HASHES", Secret.fromSecretsManager(secret, "MPD_IMPORT_TOKEN_HASHES"));
    }
  }

  /** Whether the MPD integration is active; anything but true or false is refused. */
  private static boolean isActive(Stack scope) {
    Object activate = scope.getNode().tryGetContext("activateMpdIntegration");
    if (activate == null || "false".equals(activate.toString())) return false;
    if (!"true".equals(activate.toString())) throw new IllegalArgumentException("activateMpdIntegration must be true or false");
    return true;
  }

  /** A true or false setting every active deploy must state; a dormant one may only say false. */
  private static boolean requiredSwitch(Stack scope, boolean active, String name) {
    Object value = scope.getNode().tryGetContext(name);
    if (value != null && !"true".equals(value.toString()) && !"false".equals(value.toString()))
      throw new IllegalArgumentException(name + " must be true or false");
    if (!active) {
      if ("true".equals(String.valueOf(value)))
        throw new IllegalArgumentException(name + " needs activateMpdIntegration=true");
      return false;
    }
    if (value == null) throw new IllegalArgumentException("Missing activation setting " + name + " (true or false)");
    return "true".equals(value.toString());
  }

  /**
   * Exact browser origins of approved MPD clients, such as Staff OS. They upload straight to the
   * recordings bucket, so the bucket CORS rule must list them. Empty while the integration is dormant.
   */
  static List<String> browserOrigins(Stack scope) {
    if (!isActive(scope)) return List.of();
    List<String> origins = new ArrayList<>();
    for (String raw : required(scope, "MPD_ALLOWED_ORIGINS").split(",")) {
      String origin = raw.trim();
      if (origin.isEmpty()) continue;
      // The server refuses anything but exact https origins, and browsers send lowercase hosts,
      // so reject anything else here before a deploy.
      if (!origin.matches("https://[a-z0-9-]+(\\.[a-z0-9-]+)*(:[0-9]{1,5})?"))
        throw new IllegalArgumentException("MPD_ALLOWED_ORIGINS must list exact lowercase https origins");
      String host = origin.substring("https://".length()).replaceFirst(":[0-9]+$", "");
      // Production accepts named hosts only: no localhost and no IP address literals.
      boolean local = host.equals("localhost") || host.endsWith(".localhost") || host.matches("[0-9]+(\\.[0-9]+){3}");
      if (local && !StagingConfig.ACCOUNT.equals(scope.getAccount()))
        throw new IllegalArgumentException("localhost and IP address origins are allowed only in staging");
      origins.add(origin);
    }
    return origins;
  }

  private static String required(Stack scope, String name) {
    Object value = scope.getNode().tryGetContext(name);
    if (value == null || value.toString().isBlank()) throw new IllegalArgumentException("Missing activation setting " + name);
    return value.toString();
  }
}
