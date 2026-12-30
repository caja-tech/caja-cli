"""Prints test vectors for number.rs: python3 number_vectors.py [count] [seed].
With "functions" as the only argument, prints function_vectors.txt instead, and
with "edges" edge_vectors.txt: numbers near those where number.rs takes a
shorter way.

Results are computed with far more digits than needed and then rounded once,
half to even, so they don't depend on Python's own 34-digit rounding.
"""
import random
import sys
from decimal import Context, Decimal, ROUND_CEILING, ROUND_FLOOR, ROUND_HALF_EVEN, ROUND_HALF_UP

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


def functions():
    rng = random.Random(2)
    wide = Context(prec=120, Emax=999999, Emin=-999999)
    near_one = ["1.000000000000000000000000000000001", "0.9999999999999999999999999999999999", "1.01", "0.99"]
    for _ in range(400):
        digits, spread = rng.choice([(3, 2), (18, 9), (34, 40), (34, 6100)])
        a = number(rng, digits, spread)
        x = Decimal(a)
        print("sqrt", a, 0, "result_is_undefined" if x < 0 else result(wide.sqrt(x)))
        a = rng.choice(near_one + [number(rng, digits, spread).lstrip("-") for _ in range(4)])
        b = rng.choice(near_one + ["2", "10", "0.1", "1", "0", number(rng, digits, spread).lstrip("-")])
        x, y = Decimal(a), Decimal(b)
        if x == 0 or y == 0 or y == 1:
            want = "result_is_undefined"
        else:
            want = result(wide.divide(wide.ln(x), wide.ln(y)))
        print("log", a, b, want)
    for base, power in [(2, 100), (3, 70), (7, 5), (10, 33), (5, 40)]:
        print("log", base ** power, base, power)
    print("log 1e6000 10 6000")
    for _ in range(300):
        a = number(rng, rng.choice([2, 5, 34]), rng.choice([3, 40]))
        x = Decimal(a)
        exact = Context(prec=300)
        for op, mode in [("floor", ROUND_FLOOR), ("ceil", ROUND_CEILING), ("round", ROUND_HALF_UP)]:
            print(op, a, 0, exact.add(x.to_integral_value(rounding=mode, context=exact), 0))
        places = rng.randint(0, 8)
        text = f"{exact.plus(x).quantize(Decimal(1).scaleb(-places), rounding=ROUND_HALF_EVEN, context=exact):f}"
        if Decimal(text) == 0:
            text = text.lstrip("-")
        print("fixed", a, places, text)


def edges():
    rng = random.Random(3)
    wide = Context(prec=13000, Emax=999999, Emin=-999999)
    near = [0, 5, 10, 100, 2 ** 32, 2 ** 63, 2 ** 64, 10 ** 17, 10 ** 19, 10 ** 33, 10 ** 34, 2 ** 113]
    most = 10 ** 34 - 1

    def pick():
        value = rng.choice(near) + rng.randint(-3, 3)
        if rng.random() < .3:
            value = rng.randrange(10 ** rng.randint(1, 34))
        value = max(-most, min(most, value)) * rng.choice([1, 1, -1])
        return f"{value}e{rng.choice([0, 0, 0, 0, -1, -2, -17, -33, 3])}"

    for _ in range(1500):
        op, a, b = rng.choice(["add", "sub", "mul", "div", "rem"]), pick(), pick()
        x, y = Decimal(a), Decimal(b)
        if op in ("div", "rem") and y == 0:
            print(op, a, b, "division_by_zero")
            continue
        exact = {"add": wide.add, "sub": wide.subtract, "rem": wide.remainder,
                 "mul": WIDE.multiply, "div": WIDE.divide}[op]
        print(op, a, b, result(exact(x, y)))


{("functions",): functions, ("edges",): edges}.get(tuple(sys.argv[1:]), main)()
