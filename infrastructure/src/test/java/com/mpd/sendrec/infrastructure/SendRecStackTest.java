package com.mpd.sendrec.infrastructure;

import static org.junit.jupiter.api.Assertions.*;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.Test;
import software.amazon.awscdk.*;
import software.amazon.awscdk.assertions.*;
import software.amazon.awscdk.services.ec2.*;

class SendRecStackTest {
  private static final String PRODUCTION_TOPIC = "arn:aws:sns:ap-southeast-2:537421187871:synthetic-operations";
  private final StackProps props = StackProps.builder().env(Environment.builder()
      .account(StagingConfig.ACCOUNT).region(StagingConfig.REGION).build()).build();

  private SendRecStack stack(Map<String, Object> context) {
    App app = new App(AppProps.builder().context(context).build());
    return new SendRecStack(app, "SendRecStaging", props, StagingConfig.INSTANCE, syntheticVpc(app, "SyntheticNetwork"));
  }

  private IVpc syntheticVpc(App app, String networkName) {
    Stack network = new Stack(app, networkName, props);
    return Vpc.Builder.create(network, "Vpc").maxAzs(2).subnetConfiguration(List.of(
        SubnetConfiguration.builder().name("public").subnetType(SubnetType.PUBLIC).build(),
        SubnetConfiguration.builder().name("service").subnetType(SubnetType.PRIVATE_WITH_EGRESS).build(),
        SubnetConfiguration.builder().name("data").subnetType(SubnetType.PRIVATE_ISOLATED).build())).build();
  }

  @Test void normalDeploymentHasPrivateOriginsAndStorage() {
    SendRecStack stack = stack(Map.of());
    Template template = Template.fromStack(stack);
    assertEquals(StagingConfig.ACCOUNT, stack.getAccount());
    assertEquals(StagingConfig.REGION, stack.getRegion());
    template.resourceCountIs("AWS::CloudFront::VpcOrigin", 1);
    template.hasResourceProperties("AWS::ElasticLoadBalancingV2::LoadBalancer", Map.of("Scheme", "internal",
        "LoadBalancerAttributes", Match.arrayWith(List.of(Map.of("Key", "routing.http.xff_header_processing.mode", "Value", "preserve")))));
    template.hasResourceProperties("AWS::CloudFront::Distribution", Map.of("DistributionConfig", Match.objectLike(Map.of(
        // With no ViewerCertificate or aliases, CloudFront uses its managed certificate.
        "ViewerCertificate", Match.absent(), "Aliases", Match.absent(),
        "DefaultCacheBehavior", Match.objectLike(Map.of("ViewerProtocolPolicy", "redirect-to-https",
            "CachePolicyId", "4135ea2d-6df8-44a3-9df3-4b5a84be39ad"))))));
    template.hasResource("AWS::S3::Bucket", Match.objectLike(Map.of("DeletionPolicy", "Retain", "Properties", Match.objectLike(Map.of(
        "PublicAccessBlockConfiguration", Map.of("BlockPublicAcls", true, "BlockPublicPolicy", true, "IgnorePublicAcls", true, "RestrictPublicBuckets", true),
        "BucketEncryption", Match.anyValue())))));
    template.hasResourceProperties("AWS::S3::Bucket", Map.of("VersioningConfiguration", Match.absent()));
    template.hasResourceProperties("AWS::S3::Bucket", Map.of("LifecycleConfiguration", Map.of("Rules", List.of(Map.of("Id", "ExpireOldVersions", "Status", "Enabled",
        "NoncurrentVersionExpiration", Map.of("NoncurrentDays", 30), "AbortIncompleteMultipartUpload", Map.of("DaysAfterInitiation", 7)),
        Map.of("Id", "ExpireTranscriptionStaging", "Status", "Enabled", "Prefix", "transcribe/", "ExpirationInDays", 1, "NoncurrentVersionExpiration", Map.of("NoncurrentDays", 1)),
            Map.of("Id", "RemoveTranscriptionDeleteMarkers", "Status", "Enabled", "Prefix", "transcribe/", "ExpiredObjectDeleteMarker", true)))));
    template.hasResource("AWS::RDS::DBInstance", Match.objectLike(Map.of("DeletionPolicy", "Retain", "Properties", Match.objectLike(Map.of(
        "StorageEncrypted", true, "PubliclyAccessible", false, "DBName", "sendrec",
        "EngineVersion", "18.6", "AllowMajorVersionUpgrade", true, "BackupRetentionPeriod", 7)))));
    template.resourceCountIs("AWS::IAM::User", 0);
    for (Object resource : template.findResources("AWS::SecretsManager::Secret").values()) {
      assertEquals("Retain", ((Map<?, ?>) resource).get("DeletionPolicy"));
    }
    template.hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("Cpu", "2048", "Memory", "4096",
        "ContainerDefinitions", Match.arrayWith(List.of(Match.objectLike(Map.of(
            "Environment", Match.arrayWith(List.of(Map.of("Name", "REGISTRATION_ENABLED", "Value", "false")))))))));
    for (String field : List.of("DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "JWT_SECRET")) {
      template.hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("ContainerDefinitions", Match.arrayWith(List.of(Match.objectLike(Map.of(
          "Secrets", Match.arrayWith(List.of(Match.objectLike(Map.of("Name", field, "ValueFrom", Match.anyValue()))))))))));
    }
    template.hasResourceProperties("AWS::EC2::SecurityGroupIngress", Map.of("SourcePrefixListId", "pl-b8a742d1", "FromPort", 80));
    template.hasResourceProperties("AWS::ECS::Service", Map.of("NetworkConfiguration", Map.of("AwsvpcConfiguration", Match.objectLike(Map.of("AssignPublicIp", "DISABLED")))));
    String json = template.toJSON().toString();
    assertFalse(json.contains("S3_ACCESS_KEY"));
    assertFalse(json.contains("S3_SECRET_KEY"));
  }

  @Test void bootstrapRequiresOneExplicitSourceAddress() {
    for (Map<String, Object> input : List.of(Map.<String, Object>of("bootstrap", "true"),
        Map.<String, Object>of("bootstrap", "true", "bootstrapCidr", "0.0.0.0/0"),
        Map.<String, Object>of("bootstrap", "true", "bootstrapCidr", "999.0.0.1/32"),
        Map.<String, Object>of("bootstrap", "unexpected"))) {
      assertThrows(IllegalArgumentException.class, () -> stack(input));
    }
    Template template = Template.fromStack(stack(Map.of("bootstrap", "true", "bootstrapCidr", "192.0.2.10/32")));
    template.hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("ContainerDefinitions", Match.arrayWith(List.of(Match.objectLike(Map.of(
        "Environment", Match.arrayWith(List.of(Map.of("Name", "REGISTRATION_ENABLED", "Value", "true")))))))));
    template.hasResourceProperties("AWS::CloudFront::Function", Map.of("FunctionCode", Match.stringLikeRegexp("192\\.0\\.2\\.10")));
  }

  @Test void registrationCanCloseBeforeAccessRestrictionIsRemoved() {
    Template template = Template.fromStack(stack(Map.of("bootstrap", "false", "bootstrapCidr", "192.0.2.10/32")));
    template.hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("ContainerDefinitions", Match.arrayWith(List.of(Match.objectLike(Map.of(
        "Environment", Match.arrayWith(List.of(Map.of("Name", "REGISTRATION_ENABLED", "Value", "false")))))))));
    template.hasResourceProperties("AWS::CloudFront::Function", Map.of("FunctionCode", Match.stringLikeRegexp("192\\.0\\.2\\.10")));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("bootstrap", "false", "bootstrapCidr", "0.0.0.0/0")));
  }
  @Test void productionIsIsolatedImmutableAndRunsItsStatedCount() {
    SendRecStack stack = production(Map.of());
    Template template = Template.fromStack(stack);
    template.hasResourceProperties("AWS::ECS::Service", Map.of("DesiredCount", 2, "DeploymentConfiguration", Match.objectLike(Map.of(
        "MinimumHealthyPercent", 100, "MaximumPercent", 200, "DeploymentCircuitBreaker", Map.of("Enable", true, "Rollback", true)))));
    template.hasResourceProperties("AWS::RDS::DBInstance", Map.of("DBInstanceClass", "db.t4g.small", "MultiAZ", true, "BackupRetentionPeriod", 35,
        "StorageEncrypted", true, "PubliclyAccessible", false, "DeletionProtection", true));
    // Versioning on and no recording expires; only abandoned multipart uploads and transcription staging are cleaned up.
    template.hasResourceProperties("AWS::S3::Bucket", Map.of("VersioningConfiguration", Map.of("Status", "Enabled"),
        "LifecycleConfiguration", Map.of("Rules", List.of(Map.of("Id", "AbortIncompleteUploads", "Status", "Enabled",
            "AbortIncompleteMultipartUpload", Map.of("DaysAfterInitiation", 7)),
            Map.of("Id", "ExpireTranscriptionStaging", "Status", "Enabled", "Prefix", "transcribe/", "ExpirationInDays", 1, "NoncurrentVersionExpiration", Map.of("NoncurrentDays", 1)),
            Map.of("Id", "RemoveTranscriptionDeleteMarkers", "Status", "Enabled", "Prefix", "transcribe/", "ExpiredObjectDeleteMarker", true)))));
    template.hasResourceProperties("AWS::ElasticLoadBalancingV2::TargetGroup", Map.of("HealthCheckPath", "/api/ready"));
    template.resourceCountIs("AWS::ECS::TaskDefinition", 2);
    String allTasks = template.findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(allTasks.contains("MPD_IDENTITY_ENABLED, Value=false"));
    assertTrue(allTasks.contains("MPD_EVENTS_ENABLED, Value=false"));
    assertTrue(allTasks.contains("MPD_PROCESSING_PROGRESS_ENABLED, Value=false"));
    assertTrue(allTasks.contains("MPD_WATCH_SHARE_ENABLED, Value=false"));
    assertFalse(allTasks.contains("MPD_SESSION_ENCRYPTION_KEY"));
    template.hasResourceProperties("AWS::IAM::Policy", Map.of("PolicyDocument", Match.objectLike(Map.of(
        "Statement", Match.arrayWith(List.of(Match.objectLike(Map.of("Action", "ecr:GetAuthorizationToken"))))))));
    template.resourceCountIs("AWS::CloudWatch::Alarm", 11);
    template.resourceCountIs("AWS::Events::Rule", 1);
    for (var task : template.findResources("AWS::ECS::TaskDefinition").values()) {
      String definition = task.toString();
      assertTrue(definition.contains("537421187871.dkr.ecr.ap-southeast-2."));
      assertTrue(definition.contains("/sendrec@sha256:" + "a".repeat(64)));
      assertFalse(definition.contains("REGISTRATION_ENABLED, Value=true"));
    }
    for (var alarm : template.findResources("AWS::CloudWatch::Alarm").values()) {
      String definition = alarm.toString();
      assertTrue(definition.contains("AlarmActions=[" + PRODUCTION_TOPIC + "]"));
      assertTrue(definition.contains("OKActions=[" + PRODUCTION_TOPIC + "]"));
      assertTrue(definition.contains("TreatMissingData=breaching") || definition.contains("TreatMissingData=notBreaching"));
    }
    template.hasResourceProperties("AWS::CloudWatch::Alarm", Map.of("MetricName", "FreeStorageSpace",
        "Threshold", 4.0 * 1024 * 1024 * 1024, "ComparisonOperator", "LessThanThreshold", "TreatMissingData", "breaching"));
    template.hasResourceProperties("AWS::CloudWatch::Alarm", Map.of("MetricName", "FreeableMemory",
        "Threshold", 128.0 * 1024 * 1024, "ComparisonOperator", "LessThanThreshold", "TreatMissingData", "breaching"));
    // Desired count comes from the independent probe, not this dormant template.
    template.hasResourceProperties("AWS::Lambda::Function", Map.of("Environment", Match.objectLike(Map.of(
        "Variables", Match.objectLike(Map.of("SERVICE_ARN", Match.anyValue(), "CLUSTER_ARN", Match.anyValue()))))));
    template.hasResourceProperties("AWS::IAM::Policy", Map.of("PolicyDocument", Match.objectLike(Map.of(
        "Statement", Match.arrayWith(List.of(Match.objectLike(Map.of("Action", "ecs:DescribeServices"))))))));
    int gated = 0;
    for (var alarm : template.findResources("AWS::CloudWatch::Alarm").entrySet()) {
      String definition = alarm.getValue().toString();
      if (alarm.getKey().startsWith("Database") || alarm.getKey().startsWith("BackupAgeSeconds")) {
        assertFalse(definition.contains("Expression="));
      } else {
        gated++;
        double missing = alarm.getKey().startsWith("Target5xx") ? 0.0
            : alarm.getKey().startsWith("OutboxOldestSeconds") ? 300.0 : 1.0;
        assertTrue(definition.contains("Expression=IF(desired > 0, FILL(signal, " + missing + "), 0)"));
        assertTrue(definition.contains("MetricName=ServiceDesiredCount"));
      }
    }
    assertEquals(7, gated);
    Stage.of(stack).synth();
  }

  // MPD-502: a plain deploy reset production from 2 tasks to the template's 0. Production
  // now states its count on every deploy, and staging names none, so a deploy keeps its count.
  @Test void productionRequiresItsTaskCountAndStagingKeepsItsOwn() {
    assertThrows(IllegalArgumentException.class, () -> productionWithContext(Map.of()));
    for (String bad : List.of("", "five", "-1", "0", "5")) {
      assertThrows(IllegalArgumentException.class, () -> productionWithContext(Map.of("productionTaskCount", bad)), bad);
    }
    for (int count : List.of(1, 2, 4)) {
      Template.fromStack(productionWithContext(Map.of("productionTaskCount", String.valueOf(count))))
          .hasResourceProperties("AWS::ECS::Service", Map.of("DesiredCount", count));
    }
    // A numeric context value, as cdk.json or a JSON -c gives, works the same way.
    for (Object numeric : List.<Object>of(2, 2.0)) {
      Template.fromStack(productionWithContext(Map.of("productionTaskCount", numeric)))
          .hasResourceProperties("AWS::ECS::Service", Map.of("DesiredCount", 2));
    }
    for (Object bad : List.<Object>of(2.5, 0, 5)) {
      assertThrows(IllegalArgumentException.class, () -> productionWithContext(Map.of("productionTaskCount", bad)), String.valueOf(bad));
    }
    Template.fromStack(stack(Map.of())).hasResourceProperties("AWS::ECS::Service", Map.of("DesiredCount", Match.absent()));
  }

  // Alarm math metrics are emitted in a fixed order, so an unchanged alarm does not
  // show up as modified on every deploy.
  @Test void alarmMetricsKeepAFixedOrder() {
    Map<String, Map<String, Object>> alarms = Template.fromStack(production(Map.of())).findResources("AWS::CloudWatch::Alarm");
    int checked = 0;
    for (var alarm : alarms.entrySet()) {
      @SuppressWarnings("unchecked")
      Map<String, Object> properties = (Map<String, Object>) alarm.getValue().get("Properties");
      Object metrics = properties.get("Metrics");
      if (!(metrics instanceof List<?> list)) continue;
      List<Object> ids = new java.util.ArrayList<>();
      for (Object metric : list) ids.add(((Map<?, ?>) metric).get("Id"));
      if (!ids.contains("desired")) continue;
      assertTrue(ids.indexOf("desired") < ids.indexOf("signal"), alarm.getKey() + " lists signal before desired: " + ids);
      checked++;
    }
    assertTrue(checked >= 5, "expected the application alarms' metric math, checked " + checked);
  }

  @Test void controlledStagingHasSingleMigrationAndDisabledIntegration() {
    String image = "537421187871.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:" + "a".repeat(64);
    Template template = Template.fromStack(stack(Map.of("releaseImage", image)));
    template.resourceCountIs("AWS::ECS::TaskDefinition", 2);
    template.hasResourceProperties("AWS::RDS::DBInstance", Map.of("BackupRetentionPeriod", 7, "MultiAZ", false));
    template.hasResourceProperties("AWS::ECS::Service", Map.of("DesiredCount", Match.absent()));
    template.hasResourceProperties("AWS::ElasticLoadBalancingV2::TargetGroup", Map.of("HealthCheckPath", "/api/ready"));
    String tasks = template.findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(tasks.contains("MIGRATIONS_MODE, Value=only"));
    assertTrue(tasks.contains("MIGRATIONS_MODE, Value=skip"));
    assertTrue(tasks.contains("MPD_IDENTITY_ENABLED, Value=false"));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("releaseImage", image.replace("@sha256:" + "a".repeat(64), ":latest"))));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("activateMpdIntegration", "true")));
  }

  // MPD-592: the app runs with MIGRATIONS_MODE=skip, so a controlled release migrates inside the
  // stack deploy, once the database exists and before the service moves.
  @Test void controlledReleasesMigrateOnceBeforeTheServiceMoves() {
    String image = "537421187871.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:" + "a".repeat(64);
    Template template = Template.fromStack(stack(Map.of("releaseImage", image)));
    Map<String, Map<String, Object>> runs = template.findResources("Custom::MigrationRun");
    assertEquals(1, runs.size());
    String run = runs.keySet().iterator().next();
    Map<?, ?> properties = (Map<?, ?>) runs.get(run).get("Properties");
    String migration = template.findResources("AWS::ECS::TaskDefinition", Match.objectLike(Map.of("Properties",
        Match.objectLike(Map.of("Family", "sendrec-staging-migration"))))).keySet().iterator().next();
    assertEquals(Map.of("Ref", migration), properties.get("TaskDefinition"));
    assertEquals("migration", properties.get("Container"));
    assertEquals(2, ((List<?>) properties.get("Subnets")).size());
    assertEquals(1, ((List<?>) properties.get("SecurityGroups")).size());
    String database = template.findResources("AWS::RDS::DBInstance").keySet().iterator().next();
    assertTrue(((List<?>) runs.get(run).get("DependsOn")).contains(database));
    Map<String, Object> service = template.findResources("AWS::ECS::Service").values().iterator().next();
    assertTrue(((List<?>) service.get("DependsOn")).contains(run), "the service waits for the migration");
    // Inline code, so a deploy publishes no file assets, with the Lambda's longest timeout.
    template.hasResourceProperties("AWS::Lambda::Function", Map.of("Handler", "index.handler", "Runtime", "python3.13",
        "Timeout", 900, "Code", Map.of("ZipFile", Match.stringLikeRegexp("def handler"))));
    // It may start only the migration definition, only in its cluster, and read only its own stack.
    String policies = template.findResources("AWS::IAM::Policy").toString();
    assertTrue(policies.contains("Action=ecs:RunTask, Condition={ArnEquals={ecs:cluster="), policies);
    assertTrue(policies.contains("Resource={Ref=" + migration + "}"), policies);
    assertTrue(policies.contains("Action=cloudformation:DescribeStacks, Effect=Allow, Resource={Ref=AWS::StackId}"), policies);
    assertTrue(policies.contains("Action=iam:PassRole"), policies);
    // The task's roles exist first; one answer only, within 16 minutes, and no Lambda retry.
    for (String role : List.of("MigrationTaskDefinitionExecutionRole", "MigrationTaskDefinitionTaskRole")) {
      assertTrue(runs.get(run).get("DependsOn").toString().contains(role), runs.get(run).get("DependsOn").toString());
    }
    assertEquals("960", properties.get("ServiceTimeout"));
    template.hasResourceProperties("AWS::Lambda::EventInvokeConfig", Map.of("MaximumRetryAttempts", 0));
    // A deploy that builds the image locally runs migrations in the app, as before.
    Template.fromStack(stack(Map.of())).resourceCountIs("Custom::MigrationRun", 0);
  }

  @Test void aStageMayNameItsNetworkInsteadOfALookupButOnlyInFull() {
    Map<String, Object> network = Map.of("vpcAvailabilityZones", "ap-southeast-2a,ap-southeast-2b",
        "vpcPrivateSubnetIds", "subnet-0a,subnet-0b", "vpcIsolatedSubnetIds", "subnet-1a,subnet-1b");
    App app = new App(AppProps.builder().context(network).build());
    Template template = Template.fromStack(new SendRecStack(app, "SendRecStaging", props, StagingConfig.INSTANCE));
    template.hasResourceProperties("AWS::ECS::Service", Map.of("NetworkConfiguration", Map.of("AwsvpcConfiguration",
        Match.objectLike(Map.of("Subnets", List.of("subnet-0a", "subnet-0b"))))));
    for (String key : SendRecStack.NETWORK_KEYS) {
      Map<String, Object> partial = new java.util.HashMap<>(network);
      partial.remove(key);
      assertThrows(IllegalArgumentException.class, () -> new SendRecStack(new App(AppProps.builder().context(partial).build()),
          "SendRecStaging", props, StagingConfig.INSTANCE), key);
    }
  }

  private Map<String, Object> activation(String origins) {
    Map<String, Object> context = new java.util.HashMap<>(Map.of(
        "activateMpdIntegration", "true",
        "mpdIntegrationSecretArn", "arn:aws:secretsmanager:ap-southeast-2:" + StagingConfig.ACCOUNT + ":secret:synthetic/mpd-AbCdEf",
        "MPD_COGNITO_ISSUER", "https://cognito-idp.ap-southeast-2.amazonaws.com/ap-southeast-2_synthetic",
        "MPD_COGNITO_CLIENT_ID", "synthetic-client",
        "MPD_ACCESS_URL", "https://api.example.test/api/v1/staff/video-access",
        "MPD_WORKSPACE_ID", "00000000-0000-4000-8000-000000000001",
        "MPD_TENANT_ID", "00000000-0000-4000-8000-000000000002",
        "MPD_ALLOWED_CLIENT_IDS", "synthetic-client",
        "MPD_EVENT_RECEIVER_URL", "https://api.example.test/webhook",
        "MPD_EVENT_KEY_ID", "synthetic-1"));
    context.put("MPD_ALLOWED_ORIGINS", origins);
    context.put("mpdProcessingProgress", "false");
    context.put("mpdWatchShare", "false");
    return context;
  }

  // MPD-460: the watched-share events are a required deploy setting too, so a deploy cannot send
  // an mpd-api events it does not accept, nor quietly drop them.
  @Test void watchShareIsARequiredDeploySetting() {
    String off = Template.fromStack(stack(activation("https://staff.example.test"))).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(off.contains("MPD_WATCH_SHARE_ENABLED, Value=false"));
    Map<String, Object> on = activation("https://staff.example.test");
    on.put("mpdWatchShare", "true");
    String enabled = Template.fromStack(stack(on)).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(enabled.contains("MPD_WATCH_SHARE_ENABLED, Value=true"));
    assertFalse(enabled.contains("MPD_WATCH_SHARE_ENABLED, Value=false"));
    // The two settings are independent.
    assertTrue(enabled.contains("MPD_PROCESSING_PROGRESS_ENABLED, Value=false"));
    Map<String, Object> missing = activation("https://staff.example.test");
    missing.remove("mpdWatchShare");
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(missing)).getMessage().contains("mpdWatchShare"));
    Map<String, Object> bad = activation("https://staff.example.test");
    bad.put("mpdWatchShare", "yes");
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(bad)).getMessage().contains("mpdWatchShare must be true or false"));
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdWatchShare", "true"))).getMessage().contains("needs activateMpdIntegration"));
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(Map.of("activateMpdIntegration", "false", "mpdWatchShare", "true"))).getMessage().contains("needs activateMpdIntegration"));
    String dormant = Template.fromStack(stack(Map.of("activateMpdIntegration", "false", "mpdWatchShare", "false"))).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(dormant.contains("MPD_WATCH_SHARE_ENABLED, Value=false"));
    Map<String, Object> release = activation("https://staff.example.test");
    release.put("mpdWatchShare", "true");
    release.put("releaseImage", "537421187871.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:" + "a".repeat(64));
    for (var entry : Template.fromStack(stack(release)).findResources("AWS::ECS::TaskDefinition").entrySet()) {
      boolean migration = entry.getKey().startsWith("MigrationTaskDefinition");
      boolean carries = entry.getValue().toString().contains("MPD_WATCH_SHARE_ENABLED, Value=true");
      assertEquals(!migration, carries, entry.getKey() + (migration ? " must not" : " must") + " carry the setting");
    }
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdWatchShare", "FALSE"))).getMessage().contains("must be true or false"));
  }

  // SNDR-1: the operator import is on only when a deploy names its owner.
  @Test void theVimeoImportIsOnOnlyWhenADeployNamesItsOwner() {
    String off = Template.fromStack(stack(activation("https://staff.example.test"))).findResources("AWS::ECS::TaskDefinition").toString();
    assertFalse(off.contains("MPD_IMPORT"));
    Map<String, Object> on = activation("https://staff.example.test");
    on.put("mpdImportOwnerUserId", "11111111-2222-4333-8444-555555555555");
    String tasks = Template.fromStack(stack(on)).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(tasks.contains("Name=MPD_IMPORT_OWNER_USER_ID, Value=11111111-2222-4333-8444-555555555555"), tasks);
    assertTrue(tasks.contains("Name=MPD_IMPORT_TOKEN_HASHES"), tasks);
    on.put("mpdImportOwnerUserId", "not-a-user");
    assertThrows(IllegalArgumentException.class, () -> stack(on));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdImportOwnerUserId", "11111111-2222-4333-8444-555555555555")));
  }

  @Test void resultDeliveryUsesASeparateSecretAndTheEventReceiverOrigin() {
    Map<String, Object> context = activation("https://staff.example.test");
    String off = Template.fromStack(stack(context)).findResources("AWS::ECS::TaskDefinition").toString();
    assertFalse(off.contains("MPD_RESULT_AUTHORITY"));
    context.put("mpdResultDelivery", true);
    String on = Template.fromStack(stack(context)).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(on.contains("Name=MPD_RESULT_AUTHORITY_TOKEN"));
    assertTrue(on.contains("Name=MPD_RESULT_AUTHORITY_ORIGIN, Value=https://api.example.test}"));
    context.put("MPD_EVENT_RECEIVER_URL", "http://unsafe.example.test/hook");
    assertThrows(IllegalArgumentException.class, () -> stack(context));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdResultDelivery", true)));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdResultDelivery", "yes")));
  }

  @Test void legacyPublicationNeedsAnExplicitOperatorSecretBinding() {
    Map<String, Object> context = activation("https://staff.example.test");
    String off = Template.fromStack(stack(context)).findResources("AWS::ECS::TaskDefinition").toString();
    assertFalse(off.contains("MPD_LEGACY_PUBLICATION_TOKEN_HASHES"));
    context.put("mpdLegacyPublication", true);
    String on = Template.fromStack(stack(context)).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(on.contains("Name=MPD_LEGACY_PUBLICATION_TOKEN_HASHES"));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdLegacyPublication", true)));
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdLegacyPublication", "yes")));
  }

  // An active deploy must state processing progress, so leaving it out can neither turn it off
  // nor change the application task definition by accident.
  @Test void processingProgressIsARequiredDeploySetting() {
    String off = Template.fromStack(stack(activation("https://staff.example.test"))).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(off.contains("MPD_PROCESSING_PROGRESS_ENABLED, Value=false"));
    Map<String, Object> on = activation("https://staff.example.test");
    on.put("mpdProcessingProgress", "true");
    String enabled = Template.fromStack(stack(on)).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(enabled.contains("MPD_PROCESSING_PROGRESS_ENABLED, Value=true"));
    assertFalse(enabled.contains("MPD_PROCESSING_PROGRESS_ENABLED, Value=false"));
    Map<String, Object> missing = activation("https://staff.example.test");
    missing.remove("mpdProcessingProgress");
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(missing)).getMessage().contains("mpdProcessingProgress"));
    Map<String, Object> bad = activation("https://staff.example.test");
    bad.put("mpdProcessingProgress", "yes");
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(bad)).getMessage().contains("mpdProcessingProgress must be true or false"));
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdProcessingProgress", "true"))).getMessage().contains("needs activateMpdIntegration"));
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(Map.of("activateMpdIntegration", "false", "mpdProcessingProgress", "true"))).getMessage().contains("needs activateMpdIntegration"));
    String dormant = Template.fromStack(stack(Map.of("activateMpdIntegration", "false", "mpdProcessingProgress", "false"))).findResources("AWS::ECS::TaskDefinition").toString();
    assertTrue(dormant.contains("MPD_PROCESSING_PROGRESS_ENABLED, Value=false"));
    // In a controlled release the application definition carries the value; the migration one does not need it.
    Map<String, Object> release = activation("https://staff.example.test");
    release.put("mpdProcessingProgress", "true");
    release.put("releaseImage", "537421187871.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:" + "a".repeat(64));
    Template released = Template.fromStack(stack(release));
    released.resourceCountIs("AWS::ECS::TaskDefinition", 2);
    var definitions = released.findResources("AWS::ECS::TaskDefinition");
    for (var entry : definitions.entrySet()) {
      boolean migration = entry.getKey().startsWith("MigrationTaskDefinition");
      boolean carries = entry.getValue().toString().contains("MPD_PROCESSING_PROGRESS_ENABLED, Value=true");
      assertEquals(!migration, carries, entry.getKey() + (migration ? " must not" : " must") + " carry the setting");
    }
    assertTrue(assertThrows(IllegalArgumentException.class, () -> stack(Map.of("mpdProcessingProgress", "FALSE"))).getMessage().contains("must be true or false"));
  }

  @Test void approvedMpdClientsCanUploadStraightToTheBucket() {
    Template dormant = Template.fromStack(stack(Map.of()));
    assertFalse(dormant.findResources("AWS::S3::Bucket").toString().contains("staff.example.test"));
    Template active = Template.fromStack(stack(activation("https://staff.example.test, https://localhost:5173")));
    active.hasResourceProperties("AWS::S3::Bucket", Map.of("CorsConfiguration", Map.of("CorsRules", List.of(Match.objectLike(Map.of(
        "AllowedOrigins", Match.arrayWith(List.of("https://staff.example.test", "https://localhost:5173")),
        "AllowedMethods", List.of("GET", "PUT", "HEAD")))))));
    assertThrows(IllegalArgumentException.class, () -> stack(activation("https://staff.example.test/path")));
    assertThrows(IllegalArgumentException.class, () -> stack(activation("*")));
    assertThrows(IllegalArgumentException.class, () -> stack(activation("http://localhost:5173")));
    assertThrows(IllegalArgumentException.class, () -> stack(activation("https://Staff.Example.Test")));
    assertThrows(IllegalArgumentException.class, () -> stack(activation("https://localhost.:5173")));
    for (String local : List.of("https://localhost:5173", "https://app.localhost", "https://127.0.0.1:5173", "https://10.0.0.5")) {
      App app = new App(AppProps.builder().context(activation(local)).build());
      Stack production = new Stack(app, "Production" + local.length(), StackProps.builder().env(Environment.builder()
          .account("111111111111").region(StagingConfig.REGION).build()).build());
      assertThrows(IllegalArgumentException.class, () -> MpdIntegrationConfig.browserOrigins(production), local);
      Stack staging = new Stack(app, "Staging" + local.length(), props);
      assertEquals(List.of(local), MpdIntegrationConfig.browserOrigins(staging));
    }
  }

  private static final String DOMAIN_CERTIFICATE =
      "arn:aws:acm:us-east-1:" + StagingConfig.ACCOUNT + ":certificate/00000000-0000-4000-8000-000000000003";

  /** Staging, with a custom hostname as StagingConfig will carry once its certificate exists. */
  private SendRecStack stackWithDomain(CustomDomain domain) {
    App app = new App();
    EnvironmentConfig staging = StagingConfig.INSTANCE;
    EnvironmentConfig config = new EnvironmentConfig() {
      public String environmentName() { return staging.environmentName(); }
      public String vpcId() { return staging.vpcId(); }
      public String cloudFrontPrefixListId() { return staging.cloudFrontPrefixListId(); }
      public String recordingsBucketName() { return staging.recordingsBucketName(); }
      public int taskCpu() { return staging.taskCpu(); }
      public int taskMemoryMiB() { return staging.taskMemoryMiB(); }
      public CustomDomain customDomain() { return domain; }
    };
    return new SendRecStack(app, "SendRecStaging", props, config, syntheticVpc(app, "SyntheticNetwork"));
  }

  @Test void customHostnameServesTheAppAndKeepsTheCloudFrontOrigin() {
    Template template = Template.fromStack(stackWithDomain(new CustomDomain("results-staging.example.test", DOMAIN_CERTIFICATE)));
    template.hasResourceProperties("AWS::CloudFront::Distribution", Map.of("DistributionConfig", Match.objectLike(Map.of(
        "Aliases", List.of("results-staging.example.test"),
        "ViewerCertificate", Map.of("AcmCertificateArn", DOMAIN_CERTIFICATE, "SslSupportMethod", "sni-only",
            "MinimumProtocolVersion", "TLSv1.2_2021")))));
    template.hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("ContainerDefinitions", Match.arrayWith(List.of(Match.objectLike(Map.of(
        "Environment", Match.arrayWith(List.of(Map.of("Name", "BASE_URL", "Value", "https://results-staging.example.test")))))))));
    template.hasOutput("BaseUrl", Map.of("Value", "https://results-staging.example.test"));
    // The custom origin first, then the CloudFront origin that links sent earlier still open on.
    Map<String, Object> cloudFrontOrigin = Map.of("Fn::Join", List.of("", List.of("https://",
        Map.of("Fn::GetAtt", List.of(Match.stringLikeRegexp("Distribution.*"), "DomainName")))));
    template.hasResourceProperties("AWS::S3::Bucket", Map.of("CorsConfiguration", Map.of("CorsRules", List.of(Match.objectLike(Map.of(
        "AllowedOrigins", List.of("https://results-staging.example.test", cloudFrontOrigin)))))));
  }

  @Test void stagingHasNoCustomHostnameUntilItsCertificateIsCommitted() {
    assertNull(StagingConfig.INSTANCE.customDomain());
    // A deploy context cannot add or drop the hostname.
    Template template = Template.fromStack(stack(Map.of(
        "domainName", "results-staging.example.test", "domainCertificateArn", DOMAIN_CERTIFICATE)));
    template.hasResourceProperties("AWS::CloudFront::Distribution", Map.of("DistributionConfig", Match.objectLike(Map.of(
        "Aliases", Match.absent()))));
  }

  @Test void customHostnameNeedsALowercaseNameAndAUsEast1CertificateInTheStackAccount() {
    for (String name : List.of("Results-Staging.example.test", "https://results-staging.example.test", "results", "results-.example.test")) {
      assertThrows(IllegalArgumentException.class, () -> new CustomDomain(name, DOMAIN_CERTIFICATE), name);
    }
    for (String arn : List.of(DOMAIN_CERTIFICATE.replace("us-east-1", "ap-southeast-2"), DOMAIN_CERTIFICATE + "/x", "")) {
      assertThrows(IllegalArgumentException.class, () -> new CustomDomain("results-staging.example.test", arn), arn);
    }
    CustomDomain otherAccount = new CustomDomain("results-staging.example.test", DOMAIN_CERTIFICATE.replace(StagingConfig.ACCOUNT, "111111111111"));
    assertThrows(IllegalArgumentException.class, () -> stackWithDomain(otherAccount));
  }

  @Test void productionRejectsStagingDataMutableImagesAndMissingAlertDestination() {
    String image = "537421187871.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:" + "a".repeat(64);
    String topic = "arn:aws:sns:ap-southeast-2:537421187871:synthetic-operations";
    assertThrows(IllegalArgumentException.class, () -> new ProductionConfig("537421187871", StagingConfig.INSTANCE.vpcId(), "pl-123", "isolated-bucket", image, topic, DOMAIN_CERTIFICATE));
    assertThrows(IllegalArgumentException.class, () -> new ProductionConfig("537421187871", "vpc-123", "pl-123", StagingConfig.INSTANCE.recordingsBucketName(), image, topic, DOMAIN_CERTIFICATE));
    assertThrows(IllegalArgumentException.class, () -> new ProductionConfig("537421187871", "vpc-123", "pl-123", "isolated-bucket", image.replace("@sha256:" + "a".repeat(64), ":latest"), topic, DOMAIN_CERTIFICATE));
    assertThrows(IllegalArgumentException.class, () -> new ProductionConfig("537421187871", "vpc-123", "pl-123", "isolated-bucket", image, "", DOMAIN_CERTIFICATE));
    assertThrows(IllegalArgumentException.class, () -> ProductionConfig.fromContext(new App()));
  }

  @Test void productionLinksUseResultsMpdHealthWithACertificateFromItsOwnAccount() {
    Template template = Template.fromStack(production(Map.of()));
    template.hasResourceProperties("AWS::CloudFront::Distribution", Map.of("DistributionConfig", Match.objectLike(Map.of(
        "Aliases", List.of("results.mpd.health"),
        "ViewerCertificate", Match.objectLike(Map.of("AcmCertificateArn", DOMAIN_CERTIFICATE))))));
    template.hasOutput("BaseUrl", Map.of("Value", "https://results.mpd.health"));

    String image = "537421187871.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:" + "a".repeat(64);
    for (String arn : List.of("", DOMAIN_CERTIFICATE.replace("us-east-1", "ap-southeast-2"), DOMAIN_CERTIFICATE.replace(StagingConfig.ACCOUNT, "111111111111"))) {
      assertThrows(IllegalArgumentException.class,
          () -> new ProductionConfig("537421187871", "vpc-123", "pl-123", "isolated-bucket", image, PRODUCTION_TOPIC, arn), arn);
    }
    // Every other production input present: leaving out the certificate still fails, so no deploy drops the alias.
    Map<String, Object> inputs = new java.util.HashMap<>(Map.of("productionAccount", "537421187871", "productionVpcId", "vpc-123",
        "productionCloudFrontPrefixListId", "pl-123", "productionBucket", "isolated-bucket", "productionImage", image,
        "productionAlertTopicArn", PRODUCTION_TOPIC));
    assertThrows(IllegalArgumentException.class, () -> ProductionConfig.fromContext(new App(AppProps.builder().context(inputs).build())));
    inputs.put("productionDomainCertificateArn", DOMAIN_CERTIFICATE);
    assertEquals("results.mpd.health", ProductionConfig.fromContext(new App(AppProps.builder().context(inputs).build())).customDomain().name());
  }

  @Test void productionDatabaseSizeIsMicroOrSmallAndStagingStaysMicro() {
    Template.fromStack(stack(Map.of())).hasResourceProperties("AWS::RDS::DBInstance", Map.of("DBInstanceClass", "db.t4g.micro"));
    Template.fromStack(production(Map.of("productionDatabaseSize", "micro")))
        .hasResourceProperties("AWS::RDS::DBInstance", Map.of("DBInstanceClass", "db.t4g.micro"));
    Template.fromStack(production(Map.of("productionDatabaseSize", "micro")))
        .hasResourceProperties("AWS::CloudWatch::Alarm", Map.of("MetricName", "FreeableMemory", "Threshold", 64.0 * 1024 * 1024));
    assertThrows(IllegalArgumentException.class, () -> production(Map.of("productionDatabaseSize", "large")));
  }

  @Test void shutdownHasTimeToHandBackAndCleanUp() {
    for (SendRecStack stack : List.of(stack(Map.of()), production(Map.of()))) {
      Template.fromStack(stack).hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("ContainerDefinitions", Match.arrayWith(List.of(
          Match.objectLike(Map.of("Name", "sendrec", "StopTimeout", 60))))));
    }
  }

  @Test void transcriptionProviderIsLocalUnlessAwsIsChosen() {
    for (SendRecStack local : List.of(stack(Map.of()), production(Map.of()))) {
      Template template = Template.fromStack(local);
      template.hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("ContainerDefinitions", Match.arrayWith(List.of(Match.objectLike(Map.of(
          "Environment", Match.arrayWith(List.of(Map.of("Name", "TRANSCRIPTION_PROVIDER", "Value", "local")))))))));
      assertFalse(template.toJSON().toString().contains("transcribe:"), "no Transcribe permissions without the aws provider");
    }
    for (SendRecStack aws : List.of(stack(Map.of("transcriptionProvider", "aws")), production(Map.of("transcriptionProvider", "aws")))) {
      Template template = Template.fromStack(aws);
      template.hasResourceProperties("AWS::ECS::TaskDefinition", Map.of("ContainerDefinitions", Match.arrayWith(List.of(Match.objectLike(Map.of(
          "Environment", Match.arrayWith(List.of(Map.of("Name", "TRANSCRIPTION_PROVIDER", "Value", "aws"),
              Map.of("Name", "TRANSCRIPTION_LANGUAGE_CODE", "Value", "en-AU")))))))));
      var jobs = Match.objectLike(Map.of("Fn::Join", Match.arrayWith(List.of(Match.arrayWith(List.of(
          Match.stringLikeRegexp(":transcription-job/sendrec-\\*$")))))));
      // A job may only be started with its output under transcribe/ in the recordings bucket.
      template.hasResourceProperties("AWS::IAM::Policy", Map.of("PolicyDocument", Match.objectLike(Map.of(
          "Statement", Match.arrayWith(List.of(Match.objectLike(Map.of(
              "Action", "transcribe:StartTranscriptionJob", "Effect", "Allow", "Resource", jobs,
              "Condition", Map.of(
                  "StringEquals", Map.of("transcribe:OutputBucketName", Match.objectLike(Map.of("Ref", Match.stringLikeRegexp("^Recordings")))),
                  "StringLike", Map.of("transcribe:OutputKey", "transcribe/*"))))))))));
      template.hasResourceProperties("AWS::IAM::Policy", Map.of("PolicyDocument", Match.objectLike(Map.of(
          "Statement", Match.arrayWith(List.of(Match.objectLike(Map.of(
              "Action", List.of("transcribe:GetTranscriptionJob", "transcribe:DeleteTranscriptionJob"),
              "Effect", "Allow", "Resource", jobs))))))));
      // Object calls an AWS service makes for the role are denied outside transcribe/.
      template.hasResourceProperties("AWS::IAM::Policy", Map.of("PolicyDocument", Match.objectLike(Map.of(
          "Statement", Match.arrayWith(List.of(Match.objectLike(Map.of(
              "Action", List.of("s3:GetObject*", "s3:PutObject*"), "Effect", "Deny",
              "NotResource", Match.objectLike(Map.of("Fn::Join", Match.arrayWith(List.of(Match.arrayWith(List.of(
                  Match.stringLikeRegexp("/transcribe/\\*$"))))))),
              "Condition", Map.of("Bool", Map.of("aws:ViaAWSService", "true"))))))))));
    }
    assertThrows(IllegalArgumentException.class, () -> stack(Map.of("transcriptionProvider", "openai")));
  }

  private SendRecStack production(Map<String, Object> context) {
    Map<String, Object> withCount = new java.util.HashMap<>(context);
    withCount.putIfAbsent("productionTaskCount", "2");
    return productionWithContext(withCount);
  }

  private SendRecStack productionWithContext(Map<String, Object> context) {
    App app = new App(AppProps.builder().outdir("build/synthetic-production").context(context).build());
    IVpc vpc = syntheticVpc(app, "ProductionSyntheticNetwork");
    var config = new ProductionConfig("537421187871", "vpc-123abc", "pl-b8a742d1", "synthetic-sendrec-production",
        "537421187871.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:" + "a".repeat(64),
        PRODUCTION_TOPIC, DOMAIN_CERTIFICATE);
    return new SendRecStack(app, "Production", props, config, vpc);
  }

}
