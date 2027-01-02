FROM docker.io/library/maven@sha256:1a352420f7aba21f5ad08df31bab55f74c013fb491f1ae8ab1dd7ff9ed698584
RUN mkdir -p /opt/dkw && ln -s "$JAVA_HOME" /opt/dkw/jdk-17
COPY pom.xml /tmp/seed/pom.xml
RUN cd /tmp/seed && mvn -Dmaven.repo.local=/opt/m2 --batch-mode --no-transfer-progress test-compile && chmod -R a+rX /opt/m2
ENV MAVEN_OPTS=-Dmaven.repo.local=/opt/m2
