# Copyright 2026 ARUN Authors
# SPDX-License-Identifier: Apache-2.0
import hashlib
import importlib.util
import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location('observer', Path(__file__).resolve().parents[1] / 'rdad-kube-lifecycle.py')
observer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(observer)


class KubernetesLifecycle(unittest.TestCase):
    def setUp(self):
        tmp = TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.args = SimpleNamespace(registry=Path(tmp.name), kubectl=Path('/kubectl'), kubeconfig=Path('/grant'),
                                    context='local', namespace='jobs')
        self.identity = dict(engine='native', worker='builder', wp='sample',
                             executionID='exec-' + '1' * 32, generation=1, jobSHA256='2' * 64)
        self.binding = dict(pid=43, podUID='uid', startTicks='235', executableSHA256='3' * 64)
        self.req = dict(self.identity, operation='observe', binding=self.binding)
        self.folder = self.args.registry / self.identity['executionID']
        self.folder.mkdir(mode=0o700)
        self.write('assignment.json', dict(self.identity, binding=self.binding, pod='p', container='work', containerID='r://original'))
        self.pod = {'metadata': {'uid': 'uid'},
                    'spec': {'serviceAccountName': 'builder', 'containers': [
                        {'name': 'work', 'env': [{'name': 'POD_UID', 'valueFrom': {'fieldRef': {'fieldPath': 'metadata.uid'}}}]}]},
                    'status': {'containerStatuses': [{'name': 'work', 'containerID': 'r://original', 'state': {'running': {}}}]}}
        self.calls = []
        kube = patch.object(subprocess, 'check_output', side_effect=self.kube)
        kube.start()
        self.addCleanup(kube.stop)

    def write(self, name, value):
        (self.folder / name).write_text(json.dumps(value))

    def kube(self, argv, **_):
        self.calls.append(argv)
        if 'get' in argv:
            return json.dumps(self.pod).encode() if self.pod else b''
        self.assertIn('exec', argv)
        return json.dumps({'state': 'live', 'operation': argv[-1]}).encode()

    def test_absent_before_binding_stays_unknown(self):
        self.pod = {}
        del self.req['binding']
        self.assertEqual(observer.observe(self.args, self.req), {'state':'unknown'})

    def test_replacement_container_never_receives_cancel(self):
        self.req['operation'] = 'cancel'
        self.pod['status']['containerStatuses'][0]['containerID'] = 'r://replacement'
        result = observer.observe(self.args, self.req)
        self.assertEqual(result['state'], 'lost')
        self.assertNotIn('units', result)
        self.assertEqual(len(self.calls), 1)

    def test_dead_container_with_later_matching_meter(self):
        self.pod['status']['containerStatuses'][0]['state'] = {'terminated': {'exitCode': 143}}
        self.assertNotIn('units', observer.observe(self.args, self.req))
        self.write('usage-evidence.json', {'filesApplied': 0})
        evidence = hashlib.sha256((self.folder / 'usage-evidence.json').read_bytes()).hexdigest()
        usage = dict(self.identity, units=0, binding=self.binding, evidenceSHA256=evidence)
        self.write('usage.json', dict(usage, generation=2))
        with self.assertRaises(ValueError):
            observer.observe(self.args, self.req)
        self.write('usage.json', usage)
        result = observer.observe(self.args, self.req)
        self.assertEqual((result['state'], result['units']), ('terminated', 0))
        self.assertTrue(all('exec' not in argv for argv in self.calls))

    def test_initial_cancel_binds_only_and_identical_live_polls_share_evidence(self):
        self.req['operation'] = 'cancel'
        del self.req['binding']
        first = observer.observe(self.args, self.req)
        self.assertEqual(self.calls[-1][-1], 'observe')
        second = observer.observe(self.args, self.req)
        self.assertEqual(first['evidenceSHA256'], second['evidenceSHA256'])
        self.req['binding'] = self.binding
        observer.observe(self.args, self.req)
        self.assertEqual(self.calls[-1][-1], 'cancel')


if __name__ == '__main__':
    unittest.main()
