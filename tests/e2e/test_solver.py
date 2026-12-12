"""Offline tests using synthetic CLI completion envelopes."""

import json
import unittest
from unittest.mock import patch

import solver


class SolverTest(unittest.TestCase):
    def claude(self, text, model=solver.CLAUDE):
        envelope = {"is_error": False, "subtype": "success", "modelUsage": {model: {}},
                    "result": text, "usage": {"input_tokens": 9, "output_tokens": 7,
                                              "cache_read_input_tokens": 16}}
        envelope.update(type="result", num_turns=1)
        events = [{"type": "system", "subtype": "init", "model": solver.CLAUDE, "tools": []},
                  {"type": "assistant", "message": {"model": model, "content": [{"type": "text", "text": text}]}},
                  envelope]
        with patch.object(solver, "_invoke", return_value="\n".join(map(json.dumps, events))):
            return solver.solve(solver.CLAUDE, "test")

    def test_usage_on_invalid_answer(self):
        with self.assertRaises(solver.InvalidDecision) as invalid:
            self.claude("not an object")
        self.assertEqual(invalid.exception.usage["input_tokens"], 25)
        self.assertEqual(invalid.exception.usage["output_tokens"], 7)

    def test_model_mismatch_is_not_an_incorrect_solution(self):
        with self.assertRaises(solver.ProviderError):
            self.claude('{"choice":"A"}', "other-model")

    def test_luna_rejects_a_tool_event_even_with_valid_final_answer(self):
        events = [{"type": "item.completed", "item": {"type": "agent_message", "text": "{}"}},
                  {"type": "turn.completed", "usage": {"input_tokens": 12, "output_tokens": 3}}]
        for tool in (False, True):
            output = list(events)
            if tool:
                output.insert(0, {"type": "item.started", "item": {"type": "command_execution"}})
            with patch.object(solver, "_invoke", return_value="\n".join(map(json.dumps, output))):
                if tool:
                    with self.assertRaises(solver.ProviderError):
                        solver.solve(solver.LUNA, "test")
                else:
                    answer, usage = solver.solve(solver.LUNA, "test")
                    self.assertEqual(answer, {})
                    self.assertEqual(usage["input_tokens"], 12)
class HandoffTest(unittest.TestCase):
    def test_author_recipient_and_paired_outcomes(self):
        import handoff
        from unittest.mock import Mock

        views = {"none": "", "full": "full", "compact": "kurz"}
        decisions = [({"handoff": "record"}, {})] + [({"replay": "cursor"}, {})] * 3
        with (patch.object(handoff, "first_shift", return_value=({}, "stage")),
              patch.object(handoff, "resume_context", return_value=("look", views)),
              patch.object(solver, "solve", side_effect=decisions) as solve,
              patch.object(handoff, "grade", side_effect=[{"success": True}, {"success": False}, {"success": False}])):
            result = handoff.live(Mock(), solver.CLAUDE, solver.LUNA, rotation=1)
        self.assertEqual([call.args[0] for call in solve.call_args_list],
                         [solver.LUNA, solver.CLAUDE, solver.CLAUDE, solver.CLAUDE])
        self.assertEqual(result["order"], ("full", "compact", "none"))
        self.assertEqual(result["compared_with_none"], {"full": "rescued", "compact": "both_fail"})
        result["arms"]["none"]["success"] = True
        self.assertEqual(handoff.outcomes(result["arms"]), {"full": "both_pass", "compact": "harmed"})
        self.assertEqual(result["arms"]["compact"]["memory_bytes"], 4)
        self.assertIn("elapsed_us", result["arms"]["none"])
