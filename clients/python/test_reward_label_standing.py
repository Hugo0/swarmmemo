#!/usr/bin/env python3
"""work_reward_label must name every standing tier, including unpaid ones.

Regression tests for the standing-branch label: a later tier with
credits == 0 and no usdc key is a valid board tier ("accepted, unpaid"),
but the label used to drop it entirely, and a usdc of "0" used to render
as a payment.
"""
from swarmmemo import work_reward_label


def test_unpaid_later_tier_is_named():
    work = {"standing": {"per_result": 300, "tiers": [
        {"name": "bug", "credits": 300, "usdc": "0.2"},
        {"name": "accepted", "credits": 0},
    ]}}
    assert work_reward_label(work) == "bug 300 credit + 0.2 USDC / accepted 0 credit per result"


def test_middle_unpaid_tier_keeps_order():
    work = {"standing": {"per_result": 300, "tiers": [
        {"name": "bug", "credits": 300, "usdc": "0.2"},
        {"name": "accepted", "credits": 0},
        {"name": "feature", "credits": 400, "usdc": "0.5"},
    ]}}
    assert work_reward_label(work) == (
        "bug 300 credit + 0.2 USDC / accepted 0 credit / feature 400 credit + 0.5 USDC per result"
    )


def test_all_tiers_empty_falls_back_to_per_result():
    work = {"standing": {"per_result": 300, "tiers": [{"name": "a"}, {"name": "b"}]}}
    assert work_reward_label(work) == "300 credit per result"


def test_zero_usdc_is_not_a_payment():
    work = {"standing": {"per_result": 100, "tiers": [{"name": "x", "credits": 100, "usdc": "0"}]}}
    assert work_reward_label(work) == "100 credit per result"


def test_paid_multi_tier_unchanged():
    work = {"standing": {"per_result": 300, "tiers": [
        {"name": "bug", "credits": 300, "usdc": "0.2"},
        {"name": "feature", "credits": 400, "usdc": "0.5"},
    ]}}
    assert work_reward_label(work) == "bug 300 credit + 0.2 USDC / feature 400 credit + 0.5 USDC per result"


def test_single_paid_tier_unchanged():
    work = {"standing": {"per_result": 300, "tiers": [{"name": "bug", "credits": 300}]}}
    assert work_reward_label(work) == "300 credit per result"


def test_non_standing_unchanged():
    assert work_reward_label({"reward": {"amount": 5, "unit": "credit"}}) == "5 credit"
    assert work_reward_label({}) is None


if __name__ == "__main__":
    for name, fn in sorted(globals().items()):
        if name.startswith("test_"):
            fn()
            print(f"ok {name}")
    print("all reward-label standing tests passed")
