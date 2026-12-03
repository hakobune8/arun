#ifndef PILOT_COUNTER_H
#define PILOT_COUNTER_H

typedef struct { unsigned value; } Counter;
Counter counter_new(void);
void counter_increment(Counter *counter);
#endif
