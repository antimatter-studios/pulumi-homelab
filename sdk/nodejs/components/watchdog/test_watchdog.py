import json
import os
import socket
import tempfile
import unittest
from unittest import mock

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


class Connect(unittest.TestCase):
    def setUp(self):
        self.server = socket.create_server(('127.0.0.1', 0))
        self.addCleanup(self.server.close)
        self.port = self.server.getsockname()[1]

    def test_an_open_port_is_healthy(self):
        ok, said = w.check_connect({'host': '127.0.0.1', 'ports': [self.port]})
        self.assertTrue(ok, said)

    def test_one_refused_port_is_a_failure_and_is_named(self):
        with socket.create_server(('127.0.0.1', 0)) as gone:
            closed = gone.getsockname()[1]
        ok, said = w.check_connect({'host': '127.0.0.1', 'ports': [self.port, closed]})
        self.assertFalse(ok)
        self.assertIn(str(closed), said)
        self.assertNotIn(str(self.port), said)


class CannotRun(unittest.TestCase):
    def test_a_check_that_cannot_run_is_neither_healthy_nor_a_failure(self):
        self.assertIsNone(w.run_check({'kind': 'command', 'argv': ['/no/such/program']})[0])

    def test_a_command_that_hangs_is_a_failure(self):
        self.assertFalse(w.check_command({'argv': ['sleep', '5'], 'timeoutSeconds': 0.1})[0])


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


    def test_without_an_escalation_the_action_is_tried_again_after_its_cooldown(self):
        self.assertEqual(w.should_act(2, 0, 9, 3, 2, can_escalate=False), 'act')

    def test_the_wait_doubles_up_to_its_maximum(self):
        self.assertEqual([w.cooldown_after(n, 300, 3600) for n in range(1, 7)], [300, 600, 1200, 2400, 3600, 3600])
        self.assertEqual(w.cooldown_after(10 ** 6, 300, 3600), 3600)


class Backoff(unittest.TestCase):
    def simulate(self, ok_at, hours, **settings):
        """The times of the actions over `hours`, checking once a minute."""
        d, acted = w.Decider({**w.DEFAULTS, **settings}, can_escalate=False), []
        for now in range(0, hours * 3600, 60):
            if ok_at(now, acted):
                d.healthy(now)
            elif d.failed(now) != 'none':
                acted.append(now)
                d.acted(now)
        return acted

    def test_a_healthy_machine_is_never_touched(self):
        self.assertEqual(self.simulate(lambda now, acted: True, 48), [])

    def test_short_blips_are_never_acted_on(self):
        self.assertEqual(self.simulate(lambda now, acted: now % 600 >= 180, 48, missesBeforeAction=4), [])

    def test_a_repair_that_never_helps_backs_off_to_the_maximum(self):
        acted = self.simulate(lambda now, acted: False, 24)
        gaps = [b - a for a, b in zip(acted, acted[1:])]
        self.assertEqual(gaps[:4], [300, 600, 1200, 2400])
        self.assertEqual(set(gaps[4:]), {3600})

    def test_a_repair_that_holds_only_briefly_backs_off_too(self):
        acted = self.simulate(lambda now, acted: bool(acted) and now - acted[-1] < 240, 24)
        gaps = [b - a for a, b in zip(acted, acted[1:])]
        self.assertEqual(gaps, sorted(gaps))
        self.assertGreaterEqual(gaps[-1], 3600)

    def test_a_repair_that_holds_clears_the_back_off(self):
        d = w.Decider({**w.DEFAULTS}, can_escalate=False)
        d.failed(0), d.failed(60), d.acted(60)
        d.healthy(120)
        self.assertEqual(d.actions_taken, 1)
        d.healthy(120 + 300)
        self.assertEqual(d.actions_taken, 0)


class Loop(unittest.TestCase):
    def run_loop(self, answers):
        """main() over these check answers, with the commands it would have run."""
        clock, ran, answers = [0.0], [], iter(answers)

        def sleep(seconds):
            clock[0] += seconds

        def check(_):
            try:
                return next(answers), 'said'
            except StopIteration:
                raise KeyboardInterrupt

        with tempfile.TemporaryDirectory() as folder:
            path = os.path.join(folder, 'config.json')
            with open(path, 'w', encoding='utf-8') as handle:
                json.dump({'check': {'kind': 'connect', 'ports': [1]}, 'action': {'kind': 'run', 'argv': ['repair']}}, handle)
            with mock.patch.object(w, 'run_check', check), mock.patch.object(w.time, 'sleep', sleep), \
                    mock.patch.object(w.time, 'monotonic', lambda: clock[0]), \
                    mock.patch.object(w, 'run_command', lambda argv, name: ran.append(argv) or 0), \
                    mock.patch.object(w, 'log'), self.assertRaises(KeyboardInterrupt):
                w.main(['--config', path])
        return ran

    def test_healthy_and_unknown_answers_run_nothing(self):
        self.assertEqual(self.run_loop([True] * 50 + [None] * 50 + [False] + [True] * 5), [])

    def test_a_believed_failure_runs_the_action_once_per_cooldown(self):
        self.assertEqual(self.run_loop([False, False, False, False]), [['repair']])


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
