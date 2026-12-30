//! Joins instructions that often come together, so that the interpreter has
//! fewer of them to go through. The IL doesn't have these, and a program does
//! the same with and without them. One that is traced keeps its own.

use crate::program::{Comparison, Function, Op, Register};
use crate::value::Value;
use crate::verify::each_read;

/// How often a register is written and read in a function.
#[derive(Clone, Copy, Default)]
struct Uses {
    writes: u32,
    reads: u32,
}

/// The first registers, as many as `given`, have a value from the start.
pub fn fuse(function: &mut Function, given: usize) {
    let uses = count_uses(function, given);
    let is_only_for = |register: Register| {
        let uses = uses[register as usize];
        uses.writes == 1 && uses.reads == 1
    };

    // A constant that is only used once is the same wherever that is, because
    // the verifier makes sure that it is there by then.
    let mut constants: Vec<Option<usize>> = vec![None; function.register_count];
    for (position, op) in function.code.iter().enumerate() {
        if let Op::Const(register, _) = op
            && is_only_for(*register)
        {
            constants[*register as usize] = Some(position);
        }
    }
    let mut is_target = vec![false; function.code.len()];
    for target in function.code.iter().filter_map(Op::jump_target) {
        is_target[target] = true;
    }
    let mut is_gone = vec![false; function.code.len()];
    for position in 0..function.code.len() {
        let constant = match &function.code[position] {
            Op::Arithmetic(_, _, _, b) | Op::Compare(_, _, _, b) | Op::Equal(_, _, b) => {
                constants[*b as usize]
            }
            _ => None,
        };
        let value = constant.map(|at| &function.code[at]);
        let joined = match (&function.code[position], value) {
            (Op::Arithmetic(operation, d, a, _), Some(Op::Const(_, Value::Number(b)))) => {
                Op::ArithmeticWith(*operation, *d, *a, *b)
            }
            (Op::Compare(comparison, d, a, _), Some(Op::Const(_, b @ Value::Number(_)))) => {
                Op::CompareWith(*comparison, *d, *a, b.clone())
            }
            (Op::Equal(d, a, _), Some(Op::Const(_, b))) => {
                Op::CompareWith(Comparison::Eq, *d, *a, b.clone())
            }
            _ => continue,
        };
        function.code[position] = joined;
        is_gone[constant.expect("it has a value")] = true;
    }

    // A comparison that only decides about the jump after it.
    for position in 1..function.code.len() {
        let Op::JumpIf(wanted, condition, target) = function.code[position] else {
            continue;
        };
        if !is_only_for(condition) || is_target[position] || is_gone[position - 1] {
            continue;
        }
        let before = &mut function.code[position - 1];
        let joined = match before {
            Op::Compare(comparison, d, a, b) if *d == condition => {
                Op::JumpIfCompared(*comparison, wanted, *a, *b, target)
            }
            Op::CompareWith(comparison, d, a, b) if *d == condition => {
                let b = std::mem::replace(b, Value::Nil);
                Op::JumpIfComparedWith(*comparison, wanted, *a, b, target)
            }
            _ => continue,
        };
        function.code[position] = joined;
        is_gone[position - 1] = true;
    }
    remove(function, &is_gone);
}

fn count_uses(function: &mut Function, given: usize) -> Vec<Uses> {
    let mut uses = vec![Uses::default(); function.register_count];
    uses[..given].iter_mut().for_each(|uses| uses.writes = 1);
    for op in &mut function.code {
        if let Some(register) = op.destination() {
            uses[register as usize].writes += 1;
        }
        each_read(op, &mut |read| uses[read.register() as usize].reads += 1);
    }
    uses
}

/// Takes instructions out, and moves the jumps and lines to where the others
/// are then.
fn remove(function: &mut Function, is_gone: &[bool]) {
    if !is_gone.contains(&true) {
        return;
    }
    let mut kept = 0;
    let positions: Vec<usize> = is_gone
        .iter()
        .map(|is_gone| {
            let position = kept;
            kept += usize::from(!is_gone);
            position
        })
        .collect();
    let mut position = 0;
    function.code.retain_mut(|op| {
        if let Some(target) = op.jump_target_mut() {
            *target = positions[*target];
        }
        position += 1;
        !is_gone[position - 1]
    });
    for location in &mut function.locations {
        // The last one can be after all instructions.
        location.start = positions.get(location.start).copied().unwrap_or(kept);
    }
}

#[cfg(test)]
mod tests {
    use crate::interpreter::{Limits, run};
    use crate::program::{Op, Program};
    use crate::verify::{load, load_for_trace};

    /// A program that logs what `@f` gives for 7 and then for 1.
    fn source(registers: &str, body: &str) -> String {
        format!(
            ".il 1\n.file 0 \"t.caja\"\n.needs log\n.entry @main\n\
             .func @f(%a: Number) -> Number\n{registers}  .loc 0 1\n{body}.end\n\
             .func @main() -> Nothing\n  .reg %n: Number\n  .reg %s: String\n  .loc 0 9\n  \
             const %s, \"f\"\n  const %n, 7\n  call %n, @f(%n)\n  sys _, log.info(%s, %n)\n  \
             const %n, 1\n  call %n, @f(%n)\n  sys _, log.info(%s, %n)\n  ret\n.end\n"
        )
    }

    fn output(program: &Program) -> String {
        let mut output = Vec::new();
        let result = run(program, &mut output, Limits::default());
        let error = result.err().map_or(String::new(), |trap| trap.to_string());
        String::from_utf8(output).unwrap() + &error
    }

    /// Checks what a program prints, with and without joined instructions, and
    /// gives the code of `@f`.
    fn check(registers: &str, body: &str, want: &str) -> Vec<String> {
        let source = source(registers, body);
        let program = load(&source).unwrap_or_else(|e| panic!("{e}\n{source}"));
        assert_eq!(output(&program), want, "{body}");
        assert_eq!(output(&load_for_trace(&source).unwrap()), want, "{body}");
        let name = |op: &Op| {
            let text = format!("{op:?}");
            text[..text.find('(').unwrap_or(text.len())].to_string()
        };
        program.functions[0].code.iter().map(name).collect()
    }

    const REGISTERS: &str = "  .reg %b: Number\n  .reg %c: Number\n  .reg %t: Boolean\n";

    #[test]
    fn joins_constants_comparisons_and_jumps() {
        let code = check(
            REGISTERS,
            "  const %b, 5\n  gt %t, %a, %b\n  brtrue %t, big\n  const %c, 10\n  \
             mul %a, %a, %c\n  ret %a\nbig:\n  add %a, %a, %a\n  ret %a\n",
            "[INFO] f 14\n[INFO] f 10\n",
        );
        let want = [
            "JumpIfComparedWith",
            "ArithmeticWith",
            "Return",
            "Arithmetic",
            "Return",
        ];
        assert_eq!(code, want);
    }

    #[test]
    fn parameters_have_a_value_before_their_constant() {
        check(
            REGISTERS,
            "  const %b, 1\n  add %c, %b, %a\n  const %a, 100\n  ret %c\n",
            "[INFO] f 8\n[INFO] f 2\n",
        );
    }

    #[test]
    fn keeps_what_something_else_needs() {
        // The constant is used twice.
        let code = check(
            REGISTERS,
            "  const %b, 5\n  add %a, %a, %b\n  mul %a, %a, %b\n  ret %a\n",
            "[INFO] f 60\n[INFO] f 30\n",
        );
        assert_eq!(code, ["Const", "Arithmetic", "Arithmetic", "Return"]);
        // The register has two constants.
        check(
            REGISTERS,
            "  const %b, 5\n  gt %t, %a, %b\n  brtrue %t, big\n  const %b, 6\nbig:\n  \
             add %a, %a, %b\n  ret %a\n",
            "[INFO] f 12\n[INFO] f 7\n",
        );
        // Another jump leads to between the comparison and its jump.
        let code = check(
            REGISTERS,
            "  const %t, true\n  const %b, 5\n  const %c, 1\n  jmp test\nagain:\n  \
             lt %t, %a, %b\ntest:\n  brtrue %t, more\n  ret %a\nmore:\n  \
             add %a, %a, %c\n  jmp again\n",
            "[INFO] f 8\n[INFO] f 5\n",
        );
        assert!(code.contains(&"JumpIf".to_string()), "{code:?}");
    }

    #[test]
    fn errors_keep_their_lines() {
        check(
            REGISTERS,
            "  const %b, 0\n  .loc 0 2\n  const %c, 3\n  .loc 0 3\n  sub %a, %a, %c\n  \
             .loc 0 4\n  div %a, %a, %b\n  .loc 0 5\n  ret %a\n",
            "error: division by zero\n    at f (t.caja:4)\n    at main (t.caja:9)",
        );
    }
}
