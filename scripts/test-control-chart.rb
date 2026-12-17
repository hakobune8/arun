#!/usr/bin/env ruby
# Copyright 2026 ARUN Authors
# SPDX-License-Identifier: Apache-2.0

require 'open3'
require 'yaml'

chart = File.expand_path('../charts/arun-2.1', __dir__)
values = {
  'image' => "registry.invalid/arun@sha256:#{'1' * 64}",
  'migrationDigest' => 'a' * 64, 'publicOrigin' => 'https://web.invalid',
  'gitHost' => 'github', 'authSecret' => 'oauth', 'claimA' => 'local-a', 'claimB' => 'local-b'
}
render = lambda do |changes|
  args = values.merge(changes).flat_map { |k, v| ['--set-string', "#{k}=#{v}"] }
  Open3.capture2e('helm', 'template', 'demo', chart, '--namespace', 'fixture', *args)
end
%w[github gitea].each do |host|
  text, status = render.call('gitHost' => host)
  abort text unless status.success?
  docs = YAML.load_stream(text)
  services, pods = docs.partition { |d| d['kind'] == 'Service' }
  abort 'unexpected topology' unless services.size == 3 && pods.size == 2
  web = services.find { |s| s.dig('metadata', 'name') == 'demo' }
  abort 'peer exposed' unless web.dig('spec', 'ports').map { |p| p['port'] } == [443]
  pods.each do |pod|
    spec = pod.dig('spec', 'template', 'spec')
    id = pod.dig('spec', 'template', 'metadata', 'labels', 'arun-replica')
    peer = id == 'a' ? 'b' : 'a'
    container = spec['containers'].first
    env = container['env'].to_h { |v| [v['name'], v['value']] }
    abort 'unexpected grant' if spec['automountServiceAccountToken'] || !container['args'].include?('--shared-control')
    abort 'peer mismatch' unless env['ARUN_CONTROL_PEER'] == "https://demo-#{peer}.fixture.svc:9443"
    abort 'claim mismatch' unless spec.dig('volumes', 0, 'persistentVolumeClaim', 'claimName') == "local-#{id}"
    abort 'provider mismatch' unless env.keys.grep(/OAUTH_CLIENT_ID/) == ["#{host.upcase}_OAUTH_CLIENT_ID"]
    abort 'write enabled by default' if env.keys.any? { |k| k.start_with?('GITEA_ISSUE_TOKEN_') }
    abort 'mutable control files' unless container['volumeMounts'].find { |v| v['mountPath'] == '/control' }['readOnly']
  end
end
text, status = render.call('gitHost' => 'gitea', 'giteaIssueSecrets.10' => 'fixture-ref')
abort 'incorrect issue binding' unless status.success? && text.scan('GITEA_ISSUE_TOKEN_10').size == 2
{'giteaIssueSecrets.10' => 'fixture-ref', 'image' => 'arun:latest', 'migrationDigest' => '', 'claimB' => 'local-a', 'gitHost' => 'other',
 'authSecret' => '', 'publicOrigin' => 'http://web.invalid'}.each do |key, value|
  _, status = render.call(key => value)
  abort "unsafe input accepted #{key}" if status.success?
end
puts '2 provider layouts plus a scoped reference and 7 rejected configurations passed'
