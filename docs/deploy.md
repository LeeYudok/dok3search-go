[홈](index.md) / 컨테이너 배포

# 컨테이너와 Kubernetes에 배포하기

저장소의 [Dockerfile](../Dockerfile)은 서버, 웹 화면, 이 매뉴얼, 문서 변환기 `nk`를 한 이미지에 넣는다. Windows에 직접 설치하려면 [Windows 배포](../deploy/windows/README.md)를 따른다.

## 이미지 만들기

```sh
docker build -t dok3search:0.10.1 .
```

인터넷이 없는 곳에서는 `nk` 저장소의 미러를 `--build-arg NARAK_REPO=<주소>`로 지정한다. 기반 이미지와 pnpm 패키지, Debian 패키지도 사내에서 받을 수 있어야 한다. 기반 이미지는 해시로 고정했으므로 미러에도 같은 해시가 있어야 한다.

## 폴더 하나 검색하기

```sh
docker run -d --name dok3search -p 127.0.0.1:8080:8080 \
  -v "$PWD/documents:/corpus:ro" -v dok3-data:/data \
  -e DOK3_SOURCE_DIR=/corpus dok3search:0.10.1
```

| 이미지의 값 | 내용 |
|---|---|
| 사용자 | UID와 GID 모두 `10001`. 문서 폴더를 읽고 `/data`에 쓸 수 있어야 한다 |
| 포트 | `8080` |
| 데이터 | `/data/go`. 색인과 본문을 저장하므로 볼륨을 연결한다 |
| 기본 문서 | `/app/knowledge`. `DOK3_SOURCE_DIR`을 바꾸면 쓰지 않는다 |

매뉴얼은 검색 화면과 같은 주소의 `/docs/latest/`에서 본다.

컨테이너는 모든 주소에서 요청을 받으므로 `DOK3_ENABLE_ADMIN`을 켤 수 없다. 대신 `DOK3_ADMIN_TOKEN`을 32바이트 이상으로 정하면 관리 화면을 쓸 수 있다. 브라우저는 입력한 토큰을 탭을 닫을 때까지만 보관한다. 토큰은 암호화하지 않은 헤더로 오가므로 포트를 루프백에만 열거나 TLS 프록시 뒤에 둔다. 문서는 연결한 폴더에서 바꾸고 주기 갱신으로 반영한다. 누구나 접근하는 망에 열기 전에 [보안](security.md)을 확인한다.

## Kubernetes

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: dok3search
spec:
  replicas: 1
  strategy:
    type: Recreate
  selector:
    matchLabels: {app: dok3search}
  template:
    metadata:
      labels: {app: dok3search}
    spec:
      securityContext:
        runAsNonRoot: true
        fsGroup: 10001
      containers:
        - name: dok3search
          image: registry.example.com/dok3search:0.10.1
          env:
            - {name: DOK3_SOURCE_DIR, value: /corpus}
            - {name: DOK3_REFRESH_INTERVAL_SECS, value: "300"}
          ports:
            - containerPort: 8080
          startupProbe:
            httpGet: {path: /health/ready, port: 8080}
            periodSeconds: 5
            failureThreshold: 120
          readinessProbe:
            httpGet: {path: /health/ready, port: 8080}
          resources:
            requests: {cpu: 500m, memory: 1Gi}
            limits: {memory: 4Gi}
          volumeMounts:
            - {name: corpus, mountPath: /corpus, readOnly: true}
            - {name: data, mountPath: /data}
      volumes:
        - name: corpus
          persistentVolumeClaim: {claimName: dok3search-corpus}
        - name: data
          persistentVolumeClaim: {claimName: dok3search-data}
```

- **복제본은 하나만 둔다.** 여러 프로세스가 같은 데이터 폴더를 쓰면 색인이 어긋난다. `Recreate`는 이전 파드가 끝난 뒤 새 파드를 띄우므로 교체하는 동안 검색이 끊긴다.
- **처음 색인하는 동안은 준비 상태가 아니다.** 문서가 많으면 `startupProbe`의 시간을 늘린다.
- **메모리는 전체 색인을 기준으로 잡는다.** 문서 75,158건에서 색인을 다시 만들 때 최대 2.1GB를 썼다. 문서의 크기와 사전 사용 여부에 따라 다르므로 직접 잰 값으로 정한다.

## 한국어 사전 넣기

[사전을 변환](search.md#한국어-사전으로-찾기)해 이미지나 볼륨에 두고 다음 변수를 정한다.

```sh
DOK3_DICT_PATH=/opt/dok3/ko-dic.bin
DOK3_ANALYZER_PROFILE=nori-discard
```

## 새 버전으로 올리기

1. [변경 이력](../CHANGELOG.md)에서 색인을 다시 만드는지, 되돌릴 때 주의할 점이 있는지 확인한다.
2. 서버를 멈추고 데이터 볼륨을 백업한다.
3. 이미지를 바꾸고 `/health/ready`의 `document_count`가 이전과 같은지 본다.
4. 자주 쓰는 검색어로 결과를 확인한다. 문제가 있으면 이전 이미지와 백업으로 되돌린다.

---

이전 · [에이전트 연동](agents.md)　|　다음 · [설정과 권한](configuration.md)
