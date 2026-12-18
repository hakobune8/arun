#!/usr/bin/env ruby
# Package the committed ARUN chart with the exact image approved by the signer.
require 'json'
require 'open3'
require 'optparse'
require 'tmpdir'
require 'yaml'

options = {}
parser = OptionParser.new do |opts|
  opts.banner = 'Usage: ruby scripts/package-final-chart.rb [--version 2.X.Y] --image REPO@sha256:DIGEST --key NAME --keyring FILE --output NEW_DIRECTORY'
  opts.on('--control', 'Package the 2.1 shared-control chart') { options[:control] = true }
  opts.on('--version NUMBER', 'Final version shared with the approved application image') { |v| options[:version] = v }
  opts.on('--image REF') { |v| options[:image] = v }
  opts.on('--key NAME') { |v| options[:key] = v }
  opts.on('--keyring FILE') { |v| options[:keyring] = File.realpath(v) }
  opts.on('--output DIRECTORY') { |v| options[:output] = File.expand_path(v) }
  opts.on('--passphrase-file FILE') { |v| options[:passphrase] = File.realpath(v) }
end
parser.parse!
abort parser.to_s unless ARGV.empty? && [:image, :key, :keyring, :output].all? { |k| !options[k].to_s.empty? }
version = options[:version]
abort 'An explicit Final version must be stable (2.X.Y)' if version && !version.match?(/\A2\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\z/)
abort 'Use --control for a 2.1 release and only a 2.1 version with --control' if version && version.start_with?('2.1.') != !!options[:control]
repository, digest = options[:image].split('@', 2)
abort 'Specify a registry/repository and an immutable sha256 image digest' unless
  repository.match?(%r{\A[a-z0-9.-]+(?::[0-9]+)?/(?:[a-z0-9]+[._/-])*[a-z0-9]+\z}) &&
  digest.to_s.match?(/\Asha256:[0-9a-f]{64}\z/)
output = options[:output]
abort 'Choose a new output directory' if File.exist?(output) || File.symlink?(output)

root = File.expand_path('..', __dir__)
head, status = Open3.capture2('git', '-C', root, 'rev-parse', '--verify', 'HEAD^{commit}')
abort 'Cannot identify the chart source commit' unless status.success?
head = head.strip

Dir.mktmpdir('arun-chart-', File.dirname(output)) do |work|
  chart_path = options[:control] ? 'charts/arun-2.1' : 'charts/arun-2.0'
  tar = File.join(work, 'source.tar')
  system('git', '-C', root, 'archive', '-o', tar, head, '--', chart_path, exception: true)
  system('tar', '-xf', tar, '-C', work, exception: true)
  chart = File.join(work, chart_path)
  metadata = File.join(chart, 'Chart.yaml')
  values = File.join(chart, 'values.yaml')
  spec = YAML.safe_load(File.read(metadata))
  if version
    spec['version'] = version
    spec['appVersion'] = version
  end
  spec['annotations'] ||= {}
  spec['annotations']['arun.hakobune8.github.io/image'] = options[:image]
  spec['annotations']['arun.hakobune8.github.io/source-commit'] = head
  config = YAML.safe_load(File.read(values))
  config['image'] = options[:control] ? options[:image] : { 'repository' => repository, 'digest' => digest }
  File.write(metadata, JSON.pretty_generate(spec))
  File.write(values, JSON.pretty_generate(config))

  bundle = File.join(work, 'bundle')
  Dir.mkdir(bundle, 0700)
  cmd = ['helm', 'package', chart, '--destination', bundle, '--sign',
         '--key', options[:key], '--keyring', options[:keyring]]
  cmd.concat(['--passphrase-file', options[:passphrase]]) if options[:passphrase]
  system(*cmd, exception: true)
  File.rename(bundle, output)
end
puts "Signed chart and provenance: #{output}"
