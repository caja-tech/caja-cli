# Questions about trips

An agent that only has this model answers these correctly, or says that the model has no answer.

Ana was born on 1990-06-15, Ben on 2014-07-10 and Cleo on 2024-07-20. On 2026-03-01 they booked a trip to Lisbon from 2026-07-15 to 2026-07-22, for 800 euros per adult.

1. What does the trip cost? **1600 euros.** Ben is 12 already and pays all, Cleo is 1 and pays nothing.
2. How many nights is it? **7.**
3. They cancel on 2026-07-01. What do they get back? **800 euros**, half of it, as it's 14 days before.
4. And if they cancel one day later? **400 euros**, a quarter.
5. Can Ben go on this trip alone? **No**, somebody has to be 18.
6. Can somebody go alone whose 18th birthday is the day of departure? **Yes.**
7. Could the trip end on the day it starts? **No**, it lasts at least one night.
8. Can 10 people book a trip together? **No**, at most 9.
9. What does it cost to change the destination after booking? **The model doesn't say.**
10. Is there a discount for somebody who is 70? **No**, everybody from 12 on pays the full price.

## With a universe

These are for an agent that can add to the universe. It starts with [universe.json](universe.json), and the questions come one after the other:

```bash
caja run -f trips.caja -- --universe universe.json
```

1. Who is on a trip in July 2026? **Ana and Cleo.**
2. Add a trip to Rome for Ana, from 2026-07-20 to 2026-07-24, booked on 2026-05-01, for 300 euros per adult. **Not possible,** she is in Lisbon until 2026-07-22.
3. Then add it from 2026-07-22 to 2026-07-24. **Added.** Coming home and leaving on one day is fine.
4. Add a trip to Rome for Cleo alone, from 2026-09-01 to 2026-09-05, booked on 2026-05-01, for 300 euros per adult. **Not possible,** she isn't 18.
5. Add a trip to Oslo for Ana and Dan, from 2026-08-04 to 2026-08-10, booked on 2026-05-01, for 500 euros per adult. **Not possible,** Dan is in Oslo until 2026-08-05.
6. What is the first day on which Dan can leave again? **2026-08-05.**
7. What do all trips cost together? **1600 euros**: 800, 500 and 300.
