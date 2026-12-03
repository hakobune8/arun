#!/usr/bin/env ruby
# Run the actual workflow gate and its two shell steps locally. git/gh and the
# package builder are confined to deterministic fixtures; no remote is contacted.
require 'yaml'
require 'digest'
require 'fileutils'
require 'tmpdir'
require 'open3'

ROOT = File.expand_path('..', __dir__)
def check(condition, label)
  raise label unless condition
end

workflows = Dir[File.join(ROOT, '.github/workflows/*.{yml,yaml}')].to_h { |f| [File.basename(f), YAML.safe_load(File.read(f))] }
workflow = workflows.fetch('release.yml')
events = workflow.fetch('on') { workflow.fetch(true) }
job = workflow.fetch('jobs').fetch('release')
check(events.keys == ['workflow_dispatch'], 'distribution must be manual')
check(events.fetch('workflow_dispatch').fetch('inputs').keys.sort == %w[amd64_sha256 arm64_sha256 commit tag], 'approved inputs')
check(workflow['permissions'] == {} && job['permissions'] == {'contents' => 'write'}, 'release token scope')
check(workflow['jobs'].size == 1 && workflow.dig('concurrency', 'cancel-in-progress') == false && workflow.dig('concurrency', 'group') == 'beta-distribution', 'one release at a time')
steps = job.fetch('steps')
check(steps.size == 4 && steps[0].fetch('uses').start_with?('actions/checkout@') &&
      steps[0].dig('with', 'ref') == '${{ github.sha }}' && steps[0].dig('with', 'persist-credentials') == false &&
      steps[1].fetch('uses').start_with?('actions/setup-go@') && steps[1].dig('with', 'go-version') == '1.22.12',
      'reviewed checkout and build toolchain')
check(steps[2]['env'].nil? && steps[3].dig('env', 'GH_TOKEN') == '${{ github.token }}', 'only publishing step uses gh token')
check(job.fetch('env') == {'APPROVED_COMMIT' => '${{ inputs.commit }}', 'RELEASE_TAG' => '${{ inputs.tag }}',
                            'AMD64_SHA256' => '${{ inputs.amd64_sha256 }}', 'ARM64_SHA256' => '${{ inputs.arm64_sha256 }}'}, 'workflow inputs to publisher')

workflows.reject { |name, _| name == 'release.yml' }.each do |name, spec|
  spec.fetch('jobs').each do |job_name, j|
    perms = j.fetch('permissions') { spec.fetch('permissions') }
    allowed_writes = name == 'ci.yml' && job_name == 'codeql' ? {'security-events' => 'write'} : {}
    check(perms.is_a?(Hash) && perms.select { |_, level| level == 'write' } == allowed_writes,
          "unexpected write permission in #{name} (#{job_name})")
    check(!j.fetch('steps').to_s.match?(/goreleaser-action|chart-releaser-action|build-push-action|gh release create|gh-pages|beta-distribution\.py publish/), "unexpected publishing step in #{name}")
  end
end

context = {'github.event_name' => 'workflow_dispatch', 'github.repository' => 'hakobune8/arun',
           'github.ref' => 'refs/heads/main', 'github.sha' => 'a' * 40, 'inputs.commit' => 'a' * 40,
           'github.run_attempt' => '1', 'github.actor' => 'owner', 'vars.ARUN_DISTRIBUTION_OWNER' => 'owner'}
def eligible?(job, ctx)
  job.fetch('if').split(/\s*&&\s*/).all? do |clause|
    match = /\A([\w.]+) == (?:'([^']*)'|([\w.]+))\z/.match(clause.strip) or raise "unexamined workflow guard: #{clause}"
    ctx.fetch(match[1]).casecmp(match[2] || ctx.fetch(match[3])).zero?
  end
end
check(eligible?(job, context), 'owner dispatch on the exact main SHA')
[{'github.event_name' => 'push'}, {'github.event_name' => 'pull_request'},
 {'github.event_name' => 'push', 'github.ref' => 'refs/tags/v2.0.0-beta.2'},
 {'github.event_name' => 'push', 'changed_file' => 'charts/arun/Chart.yaml'},
 {'github.ref' => 'refs/heads/topic'}, {'github.ref' => 'refs/tags/v2.0.0-beta.2'},
 {'github.run_attempt' => '2'}, {'github.sha' => 'b' * 40}, {'github.actor' => 'reviewer'},
 {'vars.ARUN_DISTRIBUTION_OWNER' => ''}, {'github.repository' => 'another/arun'}].each do |mutation|
  check(!eligible?(job, context.merge(mutation)), "unexpected workflow start: #{mutation}")
end

version = File.read(File.join(ROOT, 'internal/cli/version.go'))[/^var Version = "([^"]+)"$/, 1]
tag = "v#{version}"
digest = ->(arch) { Digest::SHA256.hexdigest("#{arch}|#{version}") }
Dir.mktmpdir('beta-distribution-') do |tmp|
  %w[bin scripts internal/cli].each { |dir| FileUtils.mkdir_p(File.join(tmp, dir)) }
  %w[Makefile internal/cli/version.go scripts/beta-distribution.py].each { |f| FileUtils.cp(File.join(ROOT, f), File.join(tmp, f)) }
  File.write(File.join(tmp, 'scripts/package-beta.py'), <<~'PY')
    import argparse, hashlib, pathlib
    p = argparse.ArgumentParser()
    for arg in ('arch', 'version', 'output'): p.add_argument('--' + arg, required=True)
    args = p.parse_args()
    name = f'arun-{args.version}-linux-{args.arch}.tar.gz'
    blob = f'{args.arch}|{args.version}'.encode()
    parent = pathlib.Path(args.output)
    (parent/name).write_bytes(blob)
    (parent/(name+'.sha256')).write_text(hashlib.sha256(blob).hexdigest()+'  '+name+'\n')
  PY
  File.write(File.join(tmp, 'bin/git'), <<~'SH')
    #!/bin/sh
    case "$*" in
      'rev-parse HEAD') printf '%s\n' "$GITHUB_SHA" ;;
      "rev-parse --verify refs/tags/$RELEASE_TAG^{commit}") printf '%s\n' "${LOCAL_TAG_SHA:-$GITHUB_SHA}" ;;
      *) exit 23 ;;
    esac
  SH
  File.write(File.join(tmp, 'bin/gh'), <<~'SH')
    #!/bin/sh
    case "$*" in
      *"/git/ref/heads/main "*) echo "commit ${REMOTE_MAIN:-$GITHUB_SHA}" ;;
      *"/git/ref/tags/$RELEASE_TAG "*) [ "${TAG_MISSING:-}" != yes ] || exit 1; echo "${TAG_TYPE:-commit} ${REMOTE_TAG:-$GITHUB_SHA}" ;;
      *"/git/tags/"*) echo "commit ${PEELED_TAG:-$GITHUB_SHA}" ;;
      *"/releases?per_page=100 "*) echo "${EXISTING_TAG:-}" ;;
      "release create "*) printf '%s\n' "$@" > "$RUNNER_TEMP/published" ;;
      *) exit 24 ;;
    esac
  SH
  %w[git gh].each { |name| File.chmod(0o700, File.join(tmp, 'bin', name)) }
  base = {'PATH' => File.join(tmp, 'bin') + ':' + ENV.fetch('PATH'), 'GITHUB_REPOSITORY' => context['github.repository'],
          'GITHUB_SHA' => context['github.sha'], 'GITHUB_REF' => context['github.ref'], 'APPROVED_COMMIT' => context['inputs.commit'],
          'RELEASE_TAG' => tag, 'AMD64_SHA256' => '', 'ARM64_SHA256' => ''}
  exercises = [
    ['amd64', {'AMD64_SHA256' => digest.call('amd64')}, true],
    ['arm64 annotated tag', {'ARM64_SHA256' => digest.call('arm64'), 'TAG_TYPE' => 'tag', 'REMOTE_TAG' => 'c'*40}, true],
    ['both', {'AMD64_SHA256' => digest.call('amd64'), 'ARM64_SHA256' => digest.call('arm64')}, true],
    ['no selection', {}, false], ['bad digest', {'AMD64_SHA256' => 'unknown'}, false],
    ['one of two mismatches', {'AMD64_SHA256' => digest.call('amd64'), 'ARM64_SHA256' => 'f'*64}, false],
    ['wrong version', {'RELEASE_TAG' => 'v2.999.999-beta.999'}, false], ['stable', {'RELEASE_TAG' => 'v2.0.0'}, false],
    ['short commit', {'APPROVED_COMMIT' => '1234'}, false], ['different checkout', {'APPROVED_COMMIT' => 'f'*40}, false],
    ['moved main', {'REMOTE_MAIN' => 'f'*40}, false], ['different local tag', {'LOCAL_TAG_SHA' => 'f'*40}, false],
    ['moved remote tag', {'REMOTE_TAG' => 'f'*40}, false], ['wrong annotated target', {'TAG_TYPE' => 'tag', 'PEELED_TAG' => 'f'*40}, false],
    ['missing remote tag', {'TAG_MISSING' => 'yes'}, false],
    ['different branch case', {'GITHUB_REF' => 'refs/heads/Main'}, false],
    ['changed archive after build', {}, false], ['changed checksum after build', {}, false],
    ['existing release or draft', {'EXISTING_TAG' => tag}, false]
  ]
  exercises.each_with_index do |(label, changes, allowed), index|
    target = File.join(tmp, "run-#{index}")
    Dir.mkdir(target)
    env = base.merge('AMD64_SHA256' => digest.call('amd64')).merge(changes)
    env['AMD64_SHA256'] = '' if ['no selection', 'arm64 annotated tag'].include?(label)
    env['RUNNER_TEMP'] = target
    ok = steps.last(2).each_with_index.all? do |step, phase|
      _out, status = Open3.capture2e(env, 'bash', '-eu', '-o', 'pipefail', '-c', step.fetch('run'), chdir: tmp, unsetenv_others: true)
      if phase.zero? && status.success? && label.end_with?('after build')
        pattern = label.include?('checksum') ? '*.sha256' : '*.tar.gz'
        File.write(Dir[File.join(target, 'beta-release', pattern)].fetch(0), 'changed')
      end
      status.success?
    end
    record = File.join(target, 'published')
    check(ok == allowed && File.exist?(record) == allowed, "wrong release result: #{label}")
    next unless allowed
    args = File.readlines(record, chomp: true)
    expected = %w[release create] + [tag, '--repo', 'hakobune8/arun', '--target', env['GITHUB_SHA'], '--verify-tag',
                                    '--prerelease', '--latest=false', '--title', "ARUN #{tag}", '--notes', 'Linux/Web Beta.']
    %w[amd64 arm64].each do |arch|
      next if env[arch.upcase + '_SHA256'].empty?
      path = File.join(target, 'beta-release', "arun-#{version}-linux-#{arch}.tar.gz")
      expected.concat([path, path + '.sha256'])
    end
    check(args == expected, "wrong public assets or pointers: #{label}")
  end
  puts "Offline distribution checks passed (12 trigger cases and #{exercises.size} archive/ref cases)."
end
