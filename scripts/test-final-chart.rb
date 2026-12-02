#!/usr/bin/env ruby
# Copyright 2026 ARUN Authors
# SPDX-License-Identifier: Apache-2.0

require 'digest'
require 'fileutils'
require 'open3'
require 'tmpdir'
require 'yaml'

def helm(*args)
  text, status = Open3.capture2e('helm', *args)
  abort "helm #{args.first} failed\n#{text}" unless status.success?
  text
end

def check(label, condition)
  abort label unless condition
end

def expect_rejection(chart, values_path, override)
  _, status = Open3.capture2e('helm', 'template', 'demo', chart, '-f', values_path, '--set-string', override)
  check("unsafe input accepted: #{override}", !status.success?)
end

chart = File.expand_path('../charts/arun-2.0', __dir__)
Dir.mktmpdir('arun-2-chart') do |tmp|
  digest = "sha256:#{'1' * 64}"
  origin = 'https://arun.test:9443'
  values = {
    'image' => { 'repository' => 'registry.test:5000/testing/arun', 'digest' => digest },
    'publicOrigin' => origin,
    'existingClaim' => 'state-02', 'authSecret' => 'web-secrets', 'tlsSecret' => 'web-tls'
  }
  values_path = File.join(tmp, 'values.yaml')
  File.write(values_path, YAML.dump(values))
  helm('lint', '--strict', chart, '-f', values_path)
  helm('package', chart, '--destination', tmp)
  package = Dir[File.join(tmp, 'arun-*.tgz')].fetch(0)
  info = YAML.safe_load(helm('show', 'chart', package))
  check('2.x chart metadata', info['name'] == 'arun' && info['version'].start_with?('2.') && info['appVersion'] == info['version'])
  rendered = helm('template', 'demo', package, '--namespace', 'arun-wp01', '-f', values_path)
  objects = YAML.load_stream(rendered).compact
  check('only the control plane and Service are deployed', objects.map { |obj| obj['kind'] }.sort == %w[Deployment Service])
  deployment = objects.find { |obj| obj['kind'] == 'Deployment' }.fetch('spec')
  service = objects.find { |obj| obj['kind'] == 'Service' }.fetch('spec')
  template = deployment.fetch('template')
  pod = template.fetch('spec')
  container = pod.fetch('containers').fetch(0)
  check('single writer rollout', deployment['replicas'] == 1 && deployment.dig('strategy', 'type') == 'Recreate')
  check('service selects controller', service['selector'] == template.dig('metadata', 'labels'))
  check('HTTPS service port', service.dig('ports', 0, 'targetPort') == 'https' && service.dig('ports', 0, 'port') == 443)
  check('service points to TLS listener', container.dig('ports', 0) == { 'name' => 'https', 'containerPort' => 8443 } && container['args'] == %w[serve --port 8443])
  check('pinned container image', container['image'] == "registry.test:5000/testing/arun@#{digest}")
  check('controller receives no cluster token', pod['automountServiceAccountToken'] == false)
  check('queue sidecars are opt-in', pod.fetch('containers').length == 1)
  check('protected PVC modes survive remount', !pod.fetch('securityContext').key?('fsGroup'))
  probe = container.dig('readinessProbe', 'httpGet')
  check('probe uses the public Host on HTTPS', probe['scheme'] == 'HTTPS' && probe['path'] == '/api/health' && probe['httpHeaders'] == [{ 'name' => 'Host', 'value' => 'arun.test:9443' }])
  volumes = pod.fetch('volumes').map { |v| [v.fetch('name'), v] }.to_h
  mounts = container.fetch('volumeMounts').map { |v| [v.fetch('mountPath'), v] }.to_h
  check('operator-owned claim', volumes.dig('state', 'persistentVolumeClaim', 'claimName') == 'state-02')
  check('protected catalog and persistent data are separate', mounts.dig('/var/lib/arun/config', 'readOnly') && mounts.dig('/var/lib/arun/config', 'subPath') == 'config' && mounts.dig('/var/lib/arun/data', 'subPath') == 'data' && mounts.dig('/var/lib/arun/data', 'name') == 'state')
  check('TLS secret reference', volumes.dig('tls', 'secret', 'secretName') == 'web-tls' && mounts.dig('/var/run/arun/tls', 'readOnly'))
  env = container.fetch('env').map { |e| [e.fetch('name'), e] }.to_h
  check('auth enabled for approved origin', env.dig('ARUN_AUTH_REQUIRED', 'value') == 'true' && env.dig('ARUN_PUBLIC_URL', 'value') == origin && env.dig('GITHUB_OAUTH_CALLBACK_URL', 'value') == "#{origin}/auth/callback")
  check('catalog on configured mount', env.dig('ARUN_RDAD_PROJECTS', 'value') == '/var/lib/arun/config/catalog.json')
  %w[GITHUB_OAUTH_CLIENT_ID GITHUB_OAUTH_CLIENT_SECRET ARUN_SESSION_SECRET].each do |key|
    check("required Secret reference for #{key}", env.dig(key, 'valueFrom', 'secretKeyRef') == { 'name' => 'web-secrets', 'key' => key })
  end
  check('GitHub App is optional for the existing catalog', !env.key?('GITHUB_APP_ID') && !volumes.key?('github-app'))
  with_app = YAML.load_stream(helm('template', 'demo', package, '-f', values_path, '--set-string', 'githubAppSecret=issue-app')).compact
  github_pod = with_app.find { |obj| obj['kind'] == 'Deployment' }.dig('spec', 'template', 'spec')
  github_container = github_pod.fetch('containers').fetch(0)
  app_env = github_container.fetch('env').to_h { |e| [e.fetch('name'), e] }
  app_volume = github_pod.fetch('volumes').find { |v| v['name'] == 'github-app' }.fetch('secret')
  app_mount = github_container.fetch('volumeMounts').find { |m| m['name'] == 'github-app' }
  check('GitHub App ID from its own Secret', app_env.dig('GITHUB_APP_ID', 'valueFrom', 'secretKeyRef') == { 'name' => 'issue-app', 'key' => 'GITHUB_APP_ID' })
  check('App key read from control plane mount', app_volume == { 'secretName' => 'issue-app', 'items' => [{ 'key' => 'GITHUB_APP_PRIVATE_KEY', 'path' => 'app.pem' }] } && app_mount.fetch('readOnly') && app_env.dig('GITHUB_APP_PRIVATE_KEY_FILE', 'value') == File.join(app_mount.fetch('mountPath'), 'app.pem'))
  check('RFC model Secret is optional', !volumes.key?('rfc-model'))
  with_rfc = YAML.load_stream(helm('template', 'demo', package, '-f', values_path, '--set-string', 'rfcModelSecret=rfc-gateway')).compact
  rfc_pod = with_rfc.find { |obj| obj['kind'] == 'Deployment' }.dig('spec', 'template', 'spec')
  rfc_secret = rfc_pod.fetch('volumes').find { |v| v['name'] == 'rfc-model' }.fetch('secret')
  rfc_mount = rfc_pod.fetch('containers').first.fetch('volumeMounts').find { |m| m['name'] == 'rfc-model' }
  check('RFC model key is mounted read-only in the controller', rfc_secret == { 'secretName' => 'rfc-gateway', 'items' => [{ 'key' => 'token', 'path' => 'token' }] } &&
        rfc_mount.fetch('readOnly') && rfc_mount.fetch('mountPath') == '/var/run/arun/rfc-model')
  managed = File.join(tmp, 'managed')
  FileUtils.cp_r(chart, managed)
  chart_yaml = File.join(managed, 'Chart.yaml')
  metadata = YAML.safe_load(File.read(chart_yaml))
  source = 'a' * 40
  metadata['annotations'] = {
    'arun.hakobune8.github.io/source-commit' => source,
    'arun.hakobune8.github.io/image' => "registry.test:5000/testing/arun@#{digest}"
  }
  File.write(chart_yaml, YAML.dump(metadata))
  %w[rancher-desktop operations].each do |environment|
    gateway_values = File.join(tmp, 'model-gateway.yaml')
    model_secret = "model-#{environment}"
    ledger = "/var/lib/arun/data/#{environment}-budget"
    File.write(gateway_values, YAML.dump(values.merge('modelGateway' => {
      'environment' => environment, 'secret' => model_secret, 'ledgerDirectory' => ledger
    })))
    _, status = Open3.capture2e('helm', 'template', 'demo', package, '-f', gateway_values)
    check('managed gateway requires the signed chart bindings', !status.success?)
    managed_objects = YAML.load_stream(helm('template', 'demo', managed, '-f', gateway_values)).compact
    model_pod = managed_objects.find { |obj| obj['kind'] == 'Deployment' }.dig('spec', 'template', 'spec')
    model_container = model_pod.fetch('containers').first
    model_env = model_container.fetch('env').to_h { |e| [e.fetch('name'), e['value']] }
    model_volume = model_pod.fetch('volumes').find { |v| v['name'] == 'model-gateway' }.fetch('secret')
    model_mount = model_container.fetch('volumeMounts').find { |m| m['name'] == 'model-gateway' }
    check('managed model environment, source, state and credential are pinned', model_env.fetch('ARUN_MODEL_ENVIRONMENT') == environment &&
      model_env.fetch('ARUN_MODEL_CANDIDATE') == source && model_env.fetch('ARUN_MODEL_BUDGET_DIRECTORY') == ledger &&
      model_env.fetch('ARUN_MODEL_KEY_FILE') == '/var/run/arun/model/token' && model_mount.fetch('readOnly') &&
      model_volume == { 'secretName' => model_secret, 'items' => [{ 'key' => 'token', 'path' => 'token' }] })
    %w[modelGateway.environment=unknown modelGateway.secret=web-secrets modelGateway.ledgerDirectory=/tmp/ledger rfcModelSecret=rfc-gateway].each do |override|
      expect_rejection(managed, gateway_values, override)
    end
  end
  queue_values = File.join(tmp, 'native-queues.yaml')
  queues = %w[first second].map do |project|
    {'project' => project, 'grant' => "/var/lib/arun/config/#{project}.json", 'worker' => "worker-#{project}", 'workerSHA256' => 'a' * 64}
  end
  File.write(queue_values, YAML.dump(values.merge('githubAppSecret' => 'issue-app', 'rfcModelSecret' => 'rfc-gateway', 'nativeQueues' => queues)))
  with_queues = YAML.load_stream(helm('template', 'demo', package, '-f', queue_values)).compact
  queue_pod = with_queues.find { |obj| obj['kind'] == 'Deployment' }.dig('spec', 'template', 'spec')
  controller, *sidecars = queue_pod.fetch('containers')
  check('two project sidecars', sidecars.map { |c| c['name'] } == %w[native-first native-second])
  check('controller sees only the transport directory mount for the sockets', controller.fetch('volumeMounts').include?(
    {'name' => 'state', 'mountPath' => '/var/run/arun/transport', 'subPath' => 'transport', 'readOnly' => true}))
  sidecars.zip(queues).each do |sidecar, queue|
    check('queue has its own socket and signed image', sidecar['image'] == controller['image'] && sidecar['args'].include?("-grant=#{queue.fetch('grant')}") &&
      sidecar['args'].include?('-native-socket=/var/run/arun/transport/native.sock') && sidecar.fetch('volumeMounts').include?(
        {'name' => 'state', 'mountPath' => '/var/run/arun/transport', 'subPath' => "transport/#{queue.fetch('project')}", 'readOnly' => true}))
    check('queue sidecar has no credential mounts or environment', sidecar.fetch('volumeMounts').all? { |m| m['name'] == 'state' } &&
      sidecar.fetch('env').map { |e| e['name'] }.sort == %w[ARUN_HOME ARUN_RDAD_PROJECTS HOME])
  end
  {'project' => queues.first['project'], 'grant' => queues.first['grant']}.each do |field, value|
    duplicate = [queues.first, queues.last.merge(field => value)]
    File.write(queue_values, YAML.dump(values.merge('nativeQueues' => duplicate)))
    output, status = Open3.capture2e('helm', 'template', 'demo', package, '-f', queue_values)
    check("duplicate Native queue #{field} rejected", !status.success? && output.include?('distinct project IDs and phase grants'))
  end
  File.write(queue_values, YAML.dump(values.merge('nativeQueues' => [queues.first.merge('grant' => '/var/lib/arun/config/../other.json')])))
  _, status = Open3.capture2e('helm', 'template', 'demo', package, '-f', queue_values)
  check('Native grant path cannot traverse out of config', !status.success?)
  %w[githubAppSecret=../outside rfcModelSecret=../outside image.digest=latest image.repository=registry.test/arun:v1 publicOrigin=http://arun.test publicOrigin=https://arun.test/path existingClaim= authSecret= tlsSecret= replicaCount=2].each do |override|
    expect_rejection(package, values_path, override)
  end
  puts "#{File.basename(package)} #{Digest::SHA256.file(package).hexdigest}"
  puts 'Offline chart lint, package, render, and configuration rejection checks passed'
end
