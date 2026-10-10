"""Offline route-repair tests: all privileged/network commands are replaced with fakes."""
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name('refresh-cluster-route.sh')
FAKE = r'''#!/usr/bin/env python3
import json, sys
from pathlib import Path
root = Path(__file__).parent
state = json.loads((root / 'state.json').read_text())
name, args = Path(sys.argv[0]).name, sys.argv[1:]
if name == 'ipconfig':
    if args[0] == 'getifaddr':
        state['reads'] = state.get('reads', 0) + 1
        (root / 'state.json').write_text(json.dumps(state))
        print('192.168.85.98' if state.get('switch') and state['reads'] > 1 else state.get('ip', '192.168.85.97'))
    else:
        print(state.get('router', '192.168.85.1'))
elif name == 'id':
    print('0')
elif name == 'curl':
    print('200' if not state.get('offline') else '000', end='')
    sys.exit(1 if state.get('offline') else 0)
elif name == 'route':
    if 'add' in args or 'change' in args:
        with (root / 'actions.jsonl').open('a') as f:
            f.write(json.dumps(args) + '\n')
        if state.get('failure'): sys.exit(1)
        state['mode'] = 'correct'
        (root / 'state.json').write_text(json.dumps(state))
    elif '-ifscope' in args:
        print('interface: en0')
    else:
        mode = state.get('mode', 'missing')
        if mode == 'missing':
            print('destination: 10.0.0.0\ninterface: utun4\nflags: <UP,DONE,CLONING,STATIC>')
        elif mode == 'vpn-host':
            print('destination: 10.80.8.5\ninterface: utun4\nflags: <UP,HOST,DONE,WASCLONED>')
        else:
            source = '192.168.85.78' if mode == 'stale' else '192.168.85.97'
            flags = 'UP,GATEWAY,HOST,DONE,WASCLONED,IFSCOPE,IFREF,GLOBAL' if mode == 'cloned-correct' else 'UP,GATEWAY,HOST,STATIC'
            print('destination: 10.80.8.5\ngateway: 192.168.85.1\ninterface: en0\nflags: <' + flags + '>\nsockaddrs: <DST,GATEWAY,IFP,IFA>\n10.80.8.5 192.168.85.1 en0 ' + source)
'''


class RouteRepairTests(unittest.TestCase):
    def run_case(self, state, expected=None, check=False, code=0):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'state.json').write_text(json.dumps(state))
            script = SCRIPT.read_text()
            for command in ['route', 'ipconfig', 'curl', 'id']:
                fake = root / command
                fake.write_text(FAKE)
                fake.chmod(0o755)
                for prefix in ['/usr/sbin/', '/usr/bin/', '/sbin/']:
                    script = script.replace(prefix + command + ' ', str(fake) + ' ')
            target = root / 'repair.sh'
            target.write_text(script)
            result = subprocess.run(['/bin/bash', str(target)] + (['--check'] if check else []), capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, code, result.stdout + result.stderr)
            action_file = root / 'actions.jsonl'
            actions = [json.loads(line) for line in action_file.read_text().splitlines()] if action_file.exists() else []
            if expected:
                self.assertEqual(actions, [['-n', expected, '-host', '10.80.8.5', '192.168.85.1', '-ifp', 'en0', '-ifa', '192.168.85.97', '-static']])
            else:
                self.assertEqual(actions, [])

    def test_add_missing_host_without_changing_vpn_network(self):
        self.run_case({'mode': 'missing'}, 'add')

    def test_replace_vpn_host(self):
        self.run_case({'mode': 'vpn-host'}, 'change')

    def test_refresh_old_ip(self):
        self.run_case({'mode': 'stale'}, 'change')

    def test_correct_route_is_noop(self):
        self.run_case({'mode': 'correct'})

    def test_macos_cloned_correct_route_is_noop(self):
        self.run_case({'mode': 'cloned-correct'})

    def test_other_network_is_noop(self):
        self.run_case({'ip': '192.168.1.5'})

    def test_wrong_gateway_is_noop(self):
        self.run_case({'router': '192.168.85.254'})

    def test_unreachable_physical_path_is_noop(self):
        self.run_case({'offline': True})

    def test_network_change_during_probe_is_noop(self):
        self.run_case({'switch': True})

    def test_check_never_modifies_routes(self):
        self.run_case({}, check=True)

    def test_route_failure_is_reported(self):
        self.run_case({'failure': True}, 'add', code=1)


if __name__ == '__main__':
    unittest.main()
