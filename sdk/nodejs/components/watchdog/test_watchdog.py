import json
import os
import tempfile
import unittest

import watchdog as w


def line(local, state='0A'):
    return f'   0: {local} 00000000:0000 {state} 00000000:00000000 00:00000000 00000000     0        0 0 1 0000000000000000 0'


class Ports(unittest.TestCase):
    def test_a_wildcard_listener_counts(self):
        lines = [line('00000000:0050'), line('00000000:01BB'), line('00000000000000000000000000000000:08AE')]
        self.assertEqual(w.listening_ports(lines, [80, 443, 2222]), {80, 443, 2222})

    def test_a_socket_on_one_address_does_not_serve_the_machines_names(self):
        self.assertEqual(w.listening_ports([line('0A2A0001:01BB'), line('00000000:0050')], [80, 443]), {80})

    def test_a_non_listening_state_is_not_a_listener(self):
        self.assertEqual(w.listening_ports([line('00000000:01BB', state='01')], [443]), set())

    def test_junk_lines_are_ignored(self):
        self.assertEqual(w.listening_ports(['  sl  local_address', '', 'garbage', line('00000000:zed')], [80]), set())

    def test_a_missing_port_is_named(self):
        # /proc/net is read for real here: whatever this machine listens on, the check agrees with it.
        ok, said = w.check_ports({'ports': []})
        self.assertTrue(ok)
        self.assertIn('listening', said)

    def test_a_port_nothing_listens_on_is_a_failure(self):
        # 1 is not a service a test machine listens on, and the check must say so.
        ok, said = w.check_ports({'ports': [1]})
        self.assertFalse(ok)
        self.assertIn('not listening: 1', said)


class Actions(unittest.TestCase):
    def test_deleting_pods_can_be_scoped_to_this_node(self):
        argv = w.action_command({'kind': 'deletePods', 'namespace': 'kube-system',
                                 'label': 'svccontroller.k3s.cattle.io/svcname=traefik', 'thisNode': True}, 's3')
        self.assertEqual(argv[:6], ['k3s', 'kubectl', '-n', 'kube-system', 'delete', 'pod'])
        self.assertIn('svccontroller.k3s.cattle.io/svcname=traefik', argv)
        self.assertIn('spec.nodeName=s3', argv)

    def test_a_pod_can_be_named_instead(self):
        argv = w.action_command({'kind': 'deletePods', 'name': 'x-1'}, 's3')
        self.assertEqual(argv[-1], 'x-1')
        self.assertNotIn('--field-selector', argv)

    def test_units_and_commands(self):
        self.assertEqual(w.action_command({'kind': 'restartUnit', 'unit': 'k3s-agent'}, 's2'),
                         ['systemctl', 'restart', 'k3s-agent'])
        self.assertEqual(w.action_command({'kind': 'run', 'argv': ['true']}, 's2'), ['true'])

    def test_an_unknown_action_is_refused_before_it_runs(self):
        with self.assertRaises(SystemExit):
            w.action_command({'kind': 'nonsense'}, 's2')


class Decision(unittest.TestCase):
    def test_one_failure_is_not_believed(self):
        self.assertEqual(w.should_act(1, 0, 0, 3, 2), 'none')
        self.assertEqual(w.should_act(2, 0, 0, 3, 2), 'act')

    def test_cooldown_holds_the_hand(self):
        self.assertEqual(w.should_act(9, 30, 0, 3, 2), 'none')

    def test_the_escalation_comes_after_the_actions_have_had_their_chance(self):
        self.assertEqual(w.should_act(2, 0, 0, 3, 2), 'act')
        self.assertEqual(w.should_act(2, 0, 3, 3, 2), 'escalate')


class Check(unittest.TestCase):
    def test_a_missing_config_is_refused(self):
        with self.assertRaises(SystemExit):
            w.main([])

    def test_an_unknown_check_is_refused(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        path = os.path.join(folder.name, 'config.json')
        with open(path, 'w', encoding='utf-8') as handle:
            json.dump({'check': {'kind': 'nonsense'}}, handle)
        with self.assertRaises(SystemExit):
            w.main(['--config', path])

    def test_a_unit_that_is_not_there_is_a_failure(self):
        ok, said = w.check_unit({'unit': 'no-such-unit-for-the-test'})
        self.assertFalse(ok)
        self.assertIn('not active', said)

    def test_a_check_written_as_a_command_reads_its_exit_status(self):
        ok, _ = w.check_command({'argv': ['true']})
        self.assertTrue(ok)
        ok, said = w.check_command({'argv': ['false']})
        self.assertFalse(ok)
        self.assertIn('exited 1', said)


if __name__ == '__main__':
    unittest.main()
