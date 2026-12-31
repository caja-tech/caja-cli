# Questions about accounting

An agent that only has this model answers these correctly, or says that the model has no answer.

Invoice 7 is for the customer Smith, issued on 2026-01-01 and due on 2026-01-15. It has 3 hours of work for 33.33 euros each, with 19 percent tax.

1. What does Smith have to pay? **118.99 euros.**
2. Smith has sent 100 euros on 2026-01-10. What is still open? **18.99 euros.**
3. What is the late fee if Smith pays on 2026-01-30? **3.57 euros**, 3 percent, since the third week has begun.
4. And if Smith pays on 2026-01-15? **Nothing.**
5. What is the late fee after a whole year? **11.90 euros**, the most is 10 percent.
6. How is the invoice booked? **118.99 debit on receivables, 99.99 credit on sales and 19 credit on tax.**
7. Smith's 100 euros are booked as a debit on the bank and a credit on receivables. What is on receivables after both entries? **18.99 euros.**
8. Could the invoice be due on 2026-01-14? **No**, a customer has at least 14 days.
9. Is an entry fine with one line for the bank, with a debit of 5 and a credit of 5? **No.** It needs two lines, and a line has only one side.
10. What discount does Smith get for paying early? **The model doesn't say.**
11. May the invoice have an item with a quantity of 0? **No**, at least 1.

## With a universe

These are for an agent that can add to the universe. It starts with [universe.json](universe.json), and the questions come one after the other:

```bash
caja run -f accounting.caja -- --universe universe.json
```

1. What does each customer still owe? **Smith 18.99 euros, Jones 214 euros.**
2. Smith sends 20 euros on 2026-01-20 for invoice 7, with the reference A2. Add the payment. **Not possible,** it's 1.01 euros too much.
3. It was 18.99 euros. Add that payment, and nothing else. **Added.**
4. Add invoice 9 for Miller: 2 hours of work for 50 euros each, 19 percent tax, issued on 2026-03-01, due on 2026-03-31. **Added,** together with its entry in the ledger: 119 debit on receivables, 100 credit on sales, 19 credit on tax. Without the entry, it isn't possible.
5. Add a payment of 50 euros on 2026-03-05 for invoice 12, with the reference A3. **Not possible,** there is no invoice 12.
6. Add an invoice 8 for Miller, otherwise like invoice 9. **Not possible,** the number is taken.
7. What is on receivables now? **351.99 euros.** The payment of 18.99 euros isn't in the ledger, and nothing in the model says that it has to be.
