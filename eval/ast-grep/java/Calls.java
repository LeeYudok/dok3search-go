class Calls {
  void run() {
    client.send();
    client
      .send(1);
    client.send(client.send(2));
    client.send(3); client.send(4);
  }
}
