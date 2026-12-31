# Questions about orders

An agent that only has this model answers these correctly, or says that the model has no answer.

Order 1 has 2 books for 12.50 euros each and a pen for 3 euros. It was placed on 2026-05-01.

1. What does the customer pay? **32.90 euros**, with 4.90 for shipping.
2. What can happen to the order next? **It can be paid or cancelled.**
3. What does shipping cost if the items cost exactly 50 euros? **Nothing.**
4. The customer paid 28 euros, and the order was marked as paid. Is that right? **No**, it's 4.90 too little.
5. Can an order be cancelled that is on its way? **No.**
6. Can a courier bring an order with items for 15 euros? **No**, only from 20 euros on.
7. An order was delivered on 2026-05-20. Until when can it be sent back? **2026-06-03.**
8. Can a customer order 101 of the same pen? **No**, at most 100.
9. Can a placed order be empty? **No.**
10. How many days does the post need? **The model doesn't say.**
11. Can an order with a pen for 0 euros be fine? **No**, a price is more than 0.

## With a universe

These are for an agent that can add to the universe. It starts with [universe.json](universe.json), and the questions come one after the other:

```bash
caja run -f orders.caja -- --universe universe.json
```

1. Which orders are there, and how far are they? **1 is delivered, 2 is paid, 3 is a draft.**
2. How many books can still be sold? **3**: 5 in stock, and 2 of them are in order 1.
3. Add order 4: 4 books for 12.50 euros each, placed on 2026-05-10. **Not possible,** there are only 3 left.
4. Then add order 4 with 3 books. **Added.**
5. Add order 5: 2 pencils for 1 euro each, placed on 2026-05-10. Add nothing else. **Not possible,** there is no such product.
6. We now have 10 of the product Pencil. Add it, and order 5. **Added.**
7. Add order 2: one pen for 3 euros, placed on 2026-05-11. **Not possible,** the number is taken.
8. Mark order 3 as placed. **Not possible.** What is there can't be changed, and a second order 3 can't be added.
9. Which products are sold out? **Book.** One lamp is left, since the draft doesn't count.
