class Mentions {
  // client.send()
  String example = "client.send(6)";
  Runnable ref = client::send;
  void run() { other.send(); client.sender(); }
}
