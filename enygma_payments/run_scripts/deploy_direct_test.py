#!/usr/bin/env python3
"""Tests for deploy_direct.py's VERIFIER_CHANGE_DELAY rule.

Each test imports deploy_direct.py afresh under a given environment, with web3
replaced by an in-memory chain, and runs its main() with the contract
deployments and the two subprocess checks stubbed: nothing is signed, sent or
run. Needs only the standard library.

    python3 enygma_payments/run_scripts/deploy_direct_test.py
"""
import importlib
import os
import sys
import tempfile
import types
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
SETTINGS = (
    "CHAIN_ID", "RPC_URL", "I_UNDERSTAND_THIS_TARGETS_A_REMOTE_CHAIN", "OWNER_KEY",
    "REVIEWED_VERIFIER_ARTIFACT", "VERIFIER_CHANGE_DELAY", "EPOCH_INTERVAL",
)
REMOTE = {
    "CHAIN_ID": "72957",
    "RPC_URL": "https://rpc.invalid",
    "I_UNDERSTAND_THIS_TARGETS_A_REMOTE_CHAIN": "1",
    "OWNER_KEY": "unused-owner",
    "REVIEWED_VERIFIER_ARTIFACT": "reviewed.json",
}
LOCAL = {"OWNER_KEY": "unused-owner"}


def fake_web3(chain_id):
    """A web3 module whose Web3 talks to an in-memory chain with this chain id."""
    class Eth:
        block_number = 1
        account = types.SimpleNamespace(from_key=lambda _key: types.SimpleNamespace(address="deployer"))

    Eth.chain_id = chain_id

    class Web3:
        HTTPProvider = staticmethod(lambda url: url)
        keccak = staticmethod(lambda hexstr: b"\x00" * 32)
        to_hex = staticmethod(lambda b: "0x" + b.hex())

        def __init__(self, _provider):
            self.eth = Eth()

        def is_connected(self):
            return True

    return types.SimpleNamespace(Web3=Web3)


def deploy(env):
    """Import deploy_direct.py under env and run main(); return the Enygma constructor arguments."""
    for name in SETTINGS:
        os.environ.pop(name, None)
    os.environ.update(env)
    sys.modules["web3"] = fake_web3(int(env.get("CHAIN_ID", "1337")))
    sys.modules.pop("deploy_direct", None)
    module = importlib.import_module("deploy_direct")
    deployed = []

    def deploy_contract(_w3, _account, _artifact, constructor_args=None):
        deployed.append(constructor_args)
        return types.SimpleNamespace(contractAddress="contract")

    module.deploy_contract = deploy_contract
    module.load_artifact = lambda _path: {"abi": [], "bytecode": "0x01", "deployedBytecode": "0x02"}
    with tempfile.TemporaryDirectory() as receipts, \
            mock.patch.object(module.subprocess, "run"), \
            mock.patch("builtins.print"):
        module.RECEIPTS_DIR = receipts
        module.RECEIPTS_PATH = os.path.join(receipts, "deploy_receipts.json")
        module.main()
    return deployed[0]


class VerifierChangeDelayTest(unittest.TestCase):
    def setUp(self):
        saved_env = dict(os.environ)
        saved_web3 = sys.modules.get("web3")
        self.addCleanup(os.environ.clear)
        self.addCleanup(os.environ.update, saved_env)
        self.addCleanup(sys.modules.pop, "deploy_direct", None)
        if saved_web3 is None:
            self.addCleanup(sys.modules.pop, "web3", None)
        else:
            self.addCleanup(sys.modules.__setitem__, "web3", saved_web3)

    def assertRefused(self, env, message):
        """deploy_direct.py exits naming VERIFIER_CHANGE_DELAY before it deploys anything."""
        with self.assertRaises(SystemExit) as stop:
            deploy(env)
        self.assertIn(message, str(stop.exception))

    def test_requires_the_delay_outside_local_hardhat(self):
        for delay in (None, ""):
            env = dict(REMOTE) if delay is None else {**REMOTE, "VERIFIER_CHANGE_DELAY": delay}
            with self.subTest(delay=delay):
                self.assertRefused(env, "set VERIFIER_CHANGE_DELAY for deployments outside local Hardhat")

    def test_refuses_a_delay_below_one_day_or_above_30_days_outside_local_hardhat(self):
        for delay in ("0", "1", "86399", "2592001"):
            with self.subTest(delay=delay):
                self.assertRefused(
                    {**REMOTE, "VERIFIER_CHANGE_DELAY": delay},
                    "VERIFIER_CHANGE_DELAY between 86400 and 2592000 seconds outside local Hardhat",
                )

    def test_refuses_a_delay_that_is_not_plain_digits(self):
        not_digits = "VERIFIER_CHANGE_DELAY to a whole number of seconds, digits only"
        for delay in ("30d", "30 days", "86400s", "1e6", "0x278d00", "86400.0", " 86400", "+86400", "86_400", "86400\n", "\u0668\u0666\u0664\u0660\u0660"):
            with self.subTest(delay=delay):
                self.assertRefused({**REMOTE, "VERIFIER_CHANGE_DELAY": delay}, not_digits)
        self.assertRefused({**LOCAL, "VERIFIER_CHANGE_DELAY": "+60"}, not_digits)

    def test_deploys_with_a_delay_from_one_day_to_30_days_outside_local_hardhat(self):
        for delay in (86400, 604800, 2592000):
            with self.subTest(delay=delay):
                args = deploy({**REMOTE, "VERIFIER_CHANGE_DELAY": str(delay)})
                self.assertEqual(args, {"_epochInterval": 30, "_verifierChangeDelay": delay})

    def test_defaults_to_zero_and_allows_up_to_30_days_on_local_hardhat(self):
        self.assertEqual(deploy(LOCAL)["_verifierChangeDelay"], 0)
        for delay in (0, 60, 2592000):
            with self.subTest(delay=delay):
                args = deploy({**LOCAL, "VERIFIER_CHANGE_DELAY": str(delay)})
                self.assertEqual(args["_verifierChangeDelay"], delay)
        self.assertRefused(
            {**LOCAL, "VERIFIER_CHANGE_DELAY": "2592001"},
            "VERIFIER_CHANGE_DELAY between 0 and 2592000 seconds (got 2592001)",
        )


if __name__ == "__main__":
    unittest.main()
