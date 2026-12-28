"""Prints test vectors for number.rs: python3 number_vectors.py [count] [seed].

Results are computed with far more digits than needed and then rounded once,
half to even, so they don't depend on Python's own 34-digit rounding.
"""
import random
import sys
from decimal import Context, Decimal, ROUND_HALF_EVEN

WIDE = Context(prec=400, Emax=999999, Emin=-999999)
TARGET = Context(prec=34, rounding=ROUND_HALF_EVEN, Emax=999999, Emin=-999999)
LIMITS = (-6143, 6144)


def result(value):
    value = TARGET.plus(value)
    if value == 0 or value.adjusted() < LIMITS[0]:
        return "0"
    return "number_too_large" if value.adjusted() > LIMITS[1] else str(value).lower().replace("e+", "e")


def number(rng, digits, spread):
    coefficient = rng.randrange(10 ** rng.randint(0, digits))
    text = f"{'-' if rng.random() < .3 else ''}{coefficient}e{rng.randint(-spread, spread)}"
    value = Decimal(text)
    in_range = value == 0 or LIMITS[0] <= value.adjusted() <= LIMITS[1]
    return text if in_range else "7"


def main():
    count = int(sys.argv[1]) if len(sys.argv) > 1 else 1200
    rng = random.Random(int(sys.argv[2]) if len(sys.argv) > 2 else 1)
    for _ in range(count):
        op = rng.choice(["add", "sub", "mul", "div", "rem", "pow", "cmp"])
        digits, spread = rng.choice([(3, 2), (18, 9), (34, 5), (34, 40), (34, 6100)])
        if op == "pow":
            digits, spread = rng.choice([(3, 1), (17, 9), (34, 20)])
        a, b = number(rng, digits, spread), number(rng, digits, spread)
        if op == "pow":
            b = rng.choice([str(rng.randint(-40, 40)), "0.5", "1.5", f"{rng.randint(-9999, 9999)}e-3"])
        x, y = Decimal(a), Decimal(b)
        if op in ("div", "rem") and y == 0:
            want = "division_by_zero"
        elif op == "pow" and x == 0 and y != 0:
            want = "division_by_zero" if y < 0 else "0"
        elif op == "pow" and y == 0:
            want = "1"
        elif op == "pow" and x < 0 and y != y.to_integral_value():
            want = "result_is_undefined"
        elif op == "cmp":
            want = str(int(WIDE.compare(x, y)))
        elif op in ("add", "sub", "rem"):
            wide = Context(prec=13000, Emax=999999, Emin=-999999)
            want = result({"add": wide.add, "sub": wide.subtract, "rem": wide.remainder}[op](x, y))
        else:
            want = result({"mul": WIDE.multiply, "div": WIDE.divide, "pow": WIDE.power}[op](x, y))
        print(op, a, b, want)


main()
